# Backup and restore

Runbook for issue #9. Scripts in `scripts/`; they use the usual PostgreSQL client
settings (`PGHOST`, `PGPORT`, `PGUSER`, `PGPASSWORD`) and need `psql`, `pg_dump` and
`pg_restore` of PostgreSQL 16 or newer.

## Why a separate role

Every table forces Row Level Security, also on its owner. `pg_dump` as `erp_owner` stops
with "query would be affected by row-level security policy", and with
`--enable-row-security` it writes a backup without the rows, silently. Backups therefore
run as `erp_backup`: it can only read (`pg_read_all_data`) and bypasses the policies.
Keep its password apart from the API's. `backend/dev/init.sql` creates it; on a database
made before that, run once as a superuser:

```sql
CREATE ROLE erp_backup LOGIN PASSWORD '...' BYPASSRLS IN ROLE pg_read_all_data;
```

Restoring loads rows into those tables too, so it needs a superuser or another role
with `BYPASSRLS` that may create databases. The roles `erp_owner` and `erp_app` must
exist on the target server.

## Where DATA_KEY lives

- **Never** in the database, in a backup, in the repository or next to the backup files.
  `backup.sh` reads nothing of it; the drill below checked that the backup does not
  contain it.
- **Running servers** get it from the host's secret store as an environment variable
  (`backend/.env` only on a developer's machine).
- **A second copy** stays offline with the owner, for example in a password manager, so
  that losing the server does not lose the data. Without the key the encrypted values in
  every backup are gone.
- **Older keys** after a replacement (docs/KEY-ROTATION.md) are kept as long as a backup
  that needs them is kept. Each backup has a `.info` file that lists the key versions it
  needs.

## Back up

```sh
PGUSER=erp_backup PGPASSWORD=... scripts/backup.sh erp /path/to/backups
```

It writes `erp-<UTC time>.dump` (pg_dump custom format), a `.sha256` checksum and a
`.info` file with the migration and the data key versions. It refuses to run as a role
that would miss rows, and checks that the file can be read before it keeps it. Copy all
three files off the database server.

## Restore

Always into a new database, never over the running one:

```sh
PGUSER=postgres scripts/restore.sh /path/to/erp-<time>.dump erp_restored
```

It checks the checksum, creates the database owned by `erp_owner` and loads everything
in one transaction: if anything fails, nothing is left half done. Then:

1. Compare with the source when it still exists: `scripts/check-restore.sh erp erp_restored`
   (tables, rows, forced Row Level Security, privileges of `erp_app`).
2. Check that the keys read every encrypted value:
   `MIGRATE_DATABASE_URL=<erp_owner on erp_restored> DATA_KEY=... erp reencrypt -dry-run`
   (with `DATA_KEY_VERSION` and `DATA_OLD_KEYS` if the `.info` file lists older keys).
3. `erp migrate` against it, to bring an older backup up to the current code.
4. Point `DATABASE_URL` and `MIGRATE_DATABASE_URL` at it and restart the servers.

## Restore drill

Run one after any change to the scripts, the roles or PostgreSQL, and at least every
quarter. Record the result here.

| Date | Where | Data | Result |
|---|---|---|---|
| 2026-12-24 | Local PostgreSQL 16.16, `main` at PR #91 with these changes | 1 tenant, 1 company, owner with two-factor login, 2 employees with private data, 3 journals posted with an Idempotency-Key | Passed, see below |

2026-12-24, in detail:

- `backup.sh` as `erp_backup`: 0.3 s; `.info` listed migration 9 and key version 1.
  As `erp_owner` it refused to start.
- The backup contained neither the data key nor an ID number in plain text.
- `restore.sh` into a new database: 0.6 s. A second run against the same name refused.
- `check-restore.sh`: 32 tables matched in rows, Row Level Security and privileges.
- `erp reencrypt -dry-run` with the right key read all 10 encrypted values and checked
  the ID number hashes; with a wrong key it stopped at the two-factor secret.
- `erp migrate` had nothing to do. `erp serve` on the restored database: the owner
  logged in with password and authenticator code, read an employee's ID number and bank
  account, and sending journal 2 again with its Idempotency-Key returned the saved answer
  without posting a fourth.
- On the restored copy, a key replacement as in docs/KEY-ROTATION.md: every value moved
  to key 2; with key 1 removed, login, private data and the duplicate ID number check
  still worked, and the old Idempotency-Key got `key_expired`.

Not covered yet: point-in-time recovery (WAL archiving), where the backup files are
stored and for how long, and a drill on the production host. These depend on the hosting
choice, which is still open (docs/TECH-STACK.md).
