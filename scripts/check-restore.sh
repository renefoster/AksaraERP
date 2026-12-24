#!/usr/bin/env bash
# Compares a restored database with its source: the same tables, the same number of rows,
# forced Row Level Security and the same privileges. For the restore drill, docs/BACKUP.md.
#
# usage: PGUSER=<superuser or erp_backup> ... scripts/check-restore.sh <source database> <restored database>
set -euo pipefail

src=${1:?usage: check-restore.sh <source database> <restored database>}
dst=${2:?usage: check-restore.sh <source database> <restored database>}

summary() {
  psql -X -q -At -v ON_ERROR_STOP=1 -d "$1" <<'SQL'
SELECT format('%s rls=%s force=%s policies=%s app=%s',
    c.relname, c.relrowsecurity, c.relforcerowsecurity,
    (SELECT count(*) FROM pg_policy p WHERE p.polrelid = c.oid),
    (SELECT string_agg(privilege_type, ',' ORDER BY privilege_type) FROM information_schema.role_table_grants g
     WHERE g.table_schema = 'public' AND g.table_name = c.relname AND g.grantee = 'erp_app'))
FROM pg_class c WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p', 'v') ORDER BY 1;
SQL
  for t in $(psql -X -q -At -d "$1" -c "SELECT relname FROM pg_class WHERE relnamespace = 'public'::regnamespace AND relkind IN ('r', 'p') ORDER BY 1"); do
    echo "$t rows=$(psql -X -q -At -v ON_ERROR_STOP=1 -d "$1" -c "SELECT count(*) FROM public.\"$t\"")"
  done
}

if diff <(summary "$src") <(summary "$dst"); then
  echo "ok: $dst matches $src ($(summary "$dst" | grep -c ' rows=') tables)"
else
  echo "check-restore.sh: $dst differs from $src" >&2
  exit 1
fi
