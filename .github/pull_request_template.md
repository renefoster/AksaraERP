<!--
Only the owner (renefoster) merges pull requests. Open this one and wait, even when it is
approved and CI is green. Hanya owner yang merge: buka PR, lalu tunggu owner.
See CONTRIBUTING.md.
-->

Closes #

## Before and after

Before:

After:

## How

<!-- The approach in a few sentences, and anything the reviewer should look at first. -->

## Data and security

<!-- Say "none" where nothing applies. -->

- Migrations:
- New or changed tables, and their isolation (tenant or company):
- Encrypted columns, data key or backups:
- API contract (docs/API.md):

## Checklist

- [ ] `gofmt -l .`, `go build ./...`, `go vet ./...` and `go test ./...` pass in `backend/`
- [ ] Tests cover success, validation, rollback, retry and isolation where they apply
- [ ] New tables have forced Row Level Security and a fixture in `internal/db/isolation_test.go`
- [ ] Docs match the change (API, architecture, accounting, runbooks)
- [ ] No secrets, `.env` files or database dumps
- [ ] I will not merge this myself
