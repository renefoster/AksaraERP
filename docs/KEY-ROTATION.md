# Replacing DATA_KEY

Runbook for issue #8. Use it when the key may have leaked, when someone who knew it
leaves, or on a fixed schedule.

## What uses the key

- Private columns (`secret.Text`), such as `employee_private.id_number` and
  `bank_account`, and the two-factor secrets in `account_mfa`.
- Hashes that refuse duplicates of a private value, such as
  `employee_private.id_number_hash`. `erp reencrypt` makes them again from the decrypted
  value, in the same update as the value.
- Saved answers to requests with an `Idempotency-Key` (`idempotency_keys.response`).
- The fingerprint of those requests (`idempotency_keys.request_hash`). It cannot be made
  again without the original request, so it stays on the old key until the row expires
  after 7 days.

Every encrypted value starts with the version of the key it was made with. `db.Encrypted`
lists the encrypted columns and their hashes; plugins add theirs with
`db.RegisterEncrypted`. A test fails when a `bytea` column is missing.

## Settings

| Variable | Meaning |
|---|---|
| `DATA_KEY` | the current key; new values use it |
| `DATA_KEY_VERSION` | its version, 1 to 255; 1 when not set |
| `DATA_OLD_KEYS` | older keys that may still be read, as `1:base64,2:base64` |

## Steps

1. Make the new key and store it where the old one is kept, never in the database or its
   backups: `openssl rand -base64 32`. Its version is the old version plus one.
2. Take a backup (docs/BACKUP.md) and keep the old key with it.
   Run `erp migrate` with the code you will use for the replacement. `erp reencrypt` reaches
   the encrypted rows of every tenant only through the `maintenance` policies of migration
   00009; without them it stops with an error and changes nothing.
3. Restart every `erp serve` with the new settings at the same moment:
   `DATA_KEY=<new>`, `DATA_KEY_VERSION=<n>`, `DATA_OLD_KEYS=<n-1>:<old>`.
   From now on new values use the new key and old values stay readable.
4. Check that every value can be opened with the loaded keys, without changing anything:

   ```sh
   erp reencrypt -dry-run
   ```

   It needs `MIGRATE_DATABASE_URL` and the same three key settings. If it stops on a row,
   that value cannot be opened with the loaded keys: find out why before going on.
5. Re-encrypt:

   ```sh
   erp reencrypt
   ```

   It works in batches (`-batch`, default 500) and commits each one, so it can run while
   the API is up. If it stops for any reason, run it again: it continues with the values
   that still use an older key and leaves the rest alone.

   Run it soon after step 3. Until a hash is made again, a duplicate of an older value
   is not refused, because the servers already hash new values with the new key. If two
   employees got the same ID number in between, the run stops at the second with a
   unique violation; correct one of the two numbers and run it again.
6. When the output shows `left on older keys 0` for every encrypted column, only the
   fingerprints still need the old key. Wait 7 days, until those Idempotency-Keys have
   expired, run `erp reencrypt -dry-run` again and check that
   `idempotency_keys.request_hash` shows only the new version.
7. Remove `DATA_OLD_KEYS` and restart. Keep the old key with the backups that were made
   before the switch: they cannot be read without it.

## If the old key leaked

Do steps 1 to 5 at once. Step 6 only concerns retries of requests from the last 7 days;
if that is not acceptable, remove `DATA_OLD_KEYS` straight away: a retry of an older
request then gets an error instead of the saved answer, and is not run twice.
