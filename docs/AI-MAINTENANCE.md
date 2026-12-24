# AI maintenance guide

This is the repository's implementation map and change checklist.

## Repository map

| Path | Responsibility |
|---|---|
| `backend/cmd/erp/` | CLI startup, migrations, API server, operator commands |
| `backend/internal/server/` | app assembly, plugin catalogue, integration tests |
| `backend/internal/platform/` | accounts, sessions, MFA, tenants, members, roles, invitations, plugins |
| `backend/internal/employee/` | core employee basics, own and team lists |
| `backend/internal/org/` | companies and branches |
| `backend/internal/ledger/` | journals and append-only general ledger |
| `backend/internal/plugins/accounting/` | accounting plugin and reports |
| `backend/internal/plugins/employees/` | Employee Management: private employee data, employment contracts |
| `backend/internal/shared/api/` | HTTP routing, authorization, transactions, errors, events, idempotency |
| `backend/internal/shared/crud/` | reusable list/get/create/update/delete stores |
| `backend/internal/shared/secret/` | AES-GCM encrypted fields |
| `backend/internal/shared/mail/` | email delivery |
| `backend/internal/shared/xlsx/` | spreadsheet export |
| `backend/internal/db/migrations/` | ordered PostgreSQL schema migrations |
| `backend/internal/db/dbtest/` | real-database test setup |

## Feature implementation paths

### Core CRUD resource

1. Add or change the SQL migration.
2. Define the output and input structs in the owning package.
3. Implement `Validate()`.
4. Configure a `crud.Store`.
5. Register it with `api.Route{Scope: api.Company}` or `api.Tenant`.
6. Add route tests in the package under `backend/internal/server/`.
7. Update `docs/API.md`.

Reuse `crud.Store` for standard list/get/create/update/delete resources.
Use custom handlers only for actions, reports, postings or workflows that CRUD
does not model.

### Accounting or ledger behavior

- Put cross-module postings in `internal/ledger` or an owning plugin.
- Post all related documents and ledger rows in the same transaction.
- Use idempotency for manual and document-driven postings.
- Keep journal rows append-only; cancellation uses reversal rows.
- Respect closed periods and existing database constraints.

### Plugin

1. Define `platform.Plugin` in `internal/plugins/<module>/`.
2. Register through `r.ForPlugin`; plugin routes are automatically gated.
3. Depend on the plugin keys declared in `Requires`.
4. Keep plugin tables in the shared migration sequence.
5. Use `api.Event` for synchronous in-transaction and retryable later work.
6. Add plugin dependency, rollback and re-enable tests.

Plugins must not import another plugin package. Shared behavior belongs in core.

### Migration

- Add the next `backend/internal/db/migrations/NNNNN_name.sql`.
- Use `isolate_tenant` for tenant-wide tables or `isolate_company` for
  company-wide tables.
- Include composite tenant/company foreign keys where the table references
  tenant or company data.
- Add indexes for tenant and company isolation columns.
- `TestEveryTableIsIsolated` automatically receives new tables.
- Add the table to `fixtures` in `internal/db/isolation_test.go`; the test fails until
  you do, and then checks reads and writes from every other tenant, company and account.
- Never put secrets in `accounts`: colleagues may read it. See `docs/RLS-AUDIT.md`.

## Change checklist

For every change, confirm:

- [ ] The owner package is correct; no cross-module import violation was added.
- [ ] RLS context is established and narrowed to a company only when required.
- [ ] Mutations use the one-request transaction and rollback on errors.
- [ ] Validation and JSON field names are explicit.
- [ ] PATCH uses `If-Match` unless the route is documented as an exception.
- [ ] Writes use `Idempotency-Key` when the API contract requires it.
- [ ] Financial values use decimal/numeric types, never float.
- [ ] Sensitive values use `secret.Text` and a `sensitive.*` entity, the column (and any
      hash of it) is in `db.Encrypted` or added with `db.RegisterEncrypted`, and its table
      has the `maintenance` policy.
- [ ] Audit changes include safe values and never encrypted/private contents.
- [ ] Tests cover success, validation, rollback, retry and isolation.
- [ ] API and architecture docs match the implementation.

## Reuse map

Before writing new code, search these packages:

- Standard HTTP operations: `internal/shared/crud`
- Route scopes and authorization: `internal/shared/api/router.go`
- Validation and errors: `internal/shared/api/errors.go`
- One-time write keys: `internal/shared/api/once.go`
- Event listeners and worker delivery: `internal/shared/api/events.go`
- Database contexts and RLS: `internal/db/db.go`
- Real database setup: `internal/db/dbtest/dbtest.go`
- Generic SQL and report patterns: `internal/plugins/accounting`

## Verification

Start PostgreSQL with `podman-compose up -d` from the repository root.
Copy `backend/.env.example` to `backend/.env` and set `DATA_KEY` before the
server runs.

```sh
cd backend
go build ./...
go vet ./...
go test -race ./...
go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...
```

`go test -race ./...` rebuilds the `erp_test` database, so run PostgreSQL with the
roles configured by `backend/dev/init.sql` first. In CI, these are the exact
required backend checks.

For a focused test:

```sh
cd backend
go test ./internal/server -run TestName
```
