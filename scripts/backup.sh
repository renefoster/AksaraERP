#!/usr/bin/env bash
# Backs up one database to a pg_dump file, with a checksum and a note of the data key
# versions needed to read it (the columns of db.Encrypted). DATA_KEY is never in the database, so never in the backup.
# See docs/BACKUP.md.
#
# usage: PGHOST=... PGPORT=... PGUSER=erp_backup PGPASSWORD=... scripts/backup.sh <database> [directory]
set -euo pipefail

db=${1:?usage: backup.sh <database> [directory]}
dir=${2:-.}
name="$dir/$db-$(date -u +%Y%m%dT%H%M%SZ)"
mkdir -p "$dir"

# Only a role that bypasses Row Level Security sees every row. Stop before writing a
# backup that silently misses data.
bypass=$(psql -X -q -At -d "$db" -c "SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = current_user")
if [ "$bypass" != t ]; then
  echo "backup.sh: connect as erp_backup (or another role with BYPASSRLS); $(psql -X -At -d "$db" -c 'SELECT current_user') would miss rows" >&2
  exit 1
fi

trap 'rm -f "$name.dump.partial"' EXIT
pg_dump --format=custom --no-password --dbname="$db" --file="$name.dump.partial"
pg_restore --list "$name.dump.partial" >/dev/null # the file is complete and readable
mv "$name.dump.partial" "$name.dump"
(cd "$(dirname "$name")" && sha256sum "$(basename "$name").dump" > "$(basename "$name").dump.sha256")

psql -X -q -At -d "$db" > "$name.dump.info" <<'SQL'
SELECT 'database: ' || current_database();
SELECT 'taken at: ' || to_char(now() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"');
SELECT 'migration: ' || max(version_id) FROM goose_db_version WHERE is_applied;
SELECT 'data key versions needed: ' || coalesce(string_agg(DISTINCT v::text, ', '), 'none') FROM (
    SELECT get_byte(secret, 0) FROM account_mfa
    UNION ALL SELECT get_byte(response, 0) FROM idempotency_keys WHERE response IS NOT NULL
    UNION ALL SELECT get_byte(id_number, 0) FROM employee_private WHERE id_number IS NOT NULL
    UNION ALL SELECT get_byte(bank_account, 0) FROM employee_private WHERE bank_account IS NOT NULL
    UNION ALL SELECT CASE WHEN length(request_hash) = 33 THEN get_byte(request_hash, 0) ELSE 1 END FROM idempotency_keys
) k (v);
SQL
echo "$name.dump"
cat "$name.dump.info"
