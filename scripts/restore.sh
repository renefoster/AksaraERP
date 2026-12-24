#!/usr/bin/env bash
# Restores a backup into a new, empty database. It never touches an existing database.
# See docs/BACKUP.md.
#
# usage: PGHOST=... PGPORT=... PGUSER=<superuser> PGPASSWORD=... scripts/restore.sh <file.dump> <new database>
set -euo pipefail

file=${1:?usage: restore.sh <file.dump> <new database>}
db=${2:?usage: restore.sh <file.dump> <new database>}

if [ -f "$file.sha256" ]; then
  (cd "$(dirname "$file")" && sha256sum --check --quiet "$(basename "$file").sha256")
else
  echo "restore.sh: no $file.sha256, the file is not checked" >&2
fi

# The tables force Row Level Security on their owner, so loading the rows needs a role that
# bypasses it. The roles erp_owner and erp_app must exist (backend/dev/init.sql).
bypass=$(psql -X -q -At -d postgres -c "SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = current_user")
if [ "$bypass" != t ]; then
  echo "restore.sh: connect as a superuser or another role with BYPASSRLS" >&2
  exit 1
fi
exists=$(psql -X -q -At -v ON_ERROR_STOP=1 -d postgres -v db="$db" <<< "SELECT count(*) FROM pg_database WHERE datname = :'db'")
if [ "$exists" != 0 ]; then
  echo "restore.sh: database $db exists; restore into a new one and switch over afterwards" >&2
  exit 1
fi

psql -X -q -v ON_ERROR_STOP=1 -d postgres -v db="$db" <<< 'CREATE DATABASE :"db" OWNER erp_owner'
pg_restore --exit-on-error --single-transaction --no-password --dbname="$db" "$file"
psql -X -q -At -d "$db" -c "SELECT 'restored ' || current_database() || ' at migration ' || max(version_id) FROM goose_db_version WHERE is_applied"
