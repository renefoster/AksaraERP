#!/usr/bin/env bash
# First-time setup: creates the bench, the ERPNext site and the .env passwords. Safe to re-run.
set -euo pipefail
cd "$(dirname "$0")"

FRAPPE_VERSION=v16.67.0
ERPNEXT_VERSION=v16.64.0
SITE=erp.localhost

if [ ! -f .env ]; then
  (umask 077; printf 'DB_ROOT_PASSWORD=%s\nADMIN_PASSWORD=%s\n' "$(openssl rand -hex 16)" "$(openssl rand -hex 12)" > .env)
fi
set -a; . ./.env; set +a

podman-compose up -d

podman-compose exec -T \
  -e DB_ROOT_PASSWORD -e ADMIN_PASSWORD \
  -e FRAPPE_VERSION="$FRAPPE_VERSION" -e ERPNEXT_VERSION="$ERPNEXT_VERSION" -e SITE="$SITE" \
  frappe bash -l <<'IN'
set -euo pipefail
if [ ! -f bench/Procfile ]; then
  bench init --skip-redis-config-generation --frappe-branch "$FRAPPE_VERSION" bench
fi
cd bench
bench set-config -g db_host mariadb
bench set-config -g redis_cache redis://redis-cache:6379
bench set-config -g redis_queue redis://redis-queue:6379
bench set-config -g redis_socketio redis://redis-queue:6379
bench set-config -gp developer_mode 1
sed -i '/redis/d' Procfile   # Redis runs in its own containers
[ -d apps/erpnext ] || bench get-app --branch "$ERPNEXT_VERSION" erpnext
for _ in $(seq 60); do (echo > /dev/tcp/mariadb/3306) 2>/dev/null && break; sleep 2; done
if [ ! -f sites/.ready ]; then
  # No --force: a half-created site must be dropped by hand, never overwritten silently
  bench new-site "$SITE" --mariadb-user-host-login-scope='%' \
    --db-root-password "$DB_ROOT_PASSWORD" --admin-password "$ADMIN_PASSWORD" --install-app erpnext
  bench use "$SITE"
  touch sites/.ready
fi
IN

podman-compose restart frappe
echo "Ready: http://erp.localhost:8000 (user Administrator, password in .env)"
