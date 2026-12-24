# Agent instructions

## Start here

Read `docs/AI-MAINTENANCE.md` before changing code. It defines the repository
map, implementation patterns, invariants and verification workflow.

Then read the feature-specific contract:

- API behavior: `docs/API.md`
- Architecture and module rules: `docs/ARCHITECTURE.md`
- Accounting behavior: `docs/ACCOUNTING.md`
- Local stack: `docs/TECH-STACK.md`

## Non-negotiable invariants

- Keep tenant and company isolation; never add a business table without forced
  Row Level Security and the matching migration tests.
- Keep one database transaction per HTTP request. Never bypass `api.Ctx` or
  `db.Enter` in a feature path.
- Use `decimal.Decimal` and PostgreSQL `numeric` for money and quantities.
- Use encrypted `secret.Text` only for entities that start with `sensitive.`.
- POST and other state changes must use one idempotency key if they post,
  create external side effects or could be retried.
- Preserve API error shapes and status codes from `docs/API.md`.
- Core code must not import `internal/plugins/*`; plugins use core services.
- Add focused PostgreSQL-backed tests for behavior and isolation.

## Working rules

Only the owner (renefoster) merges pull requests: open one with the template and wait,
even when it is approved and CI is green. See [CONTRIBUTING.md](CONTRIBUTING.md).

1. Make the smallest complete change.
2. Follow existing `crud.Store`, `api.Route`, migration and test patterns.
3. Update `docs/API.md` when an endpoint contract changes.
4. Update architecture or accounting docs when a domain rule changes.
5. Run `go build ./...`, `go vet ./...`, and `go test -race ./...` from `backend/`.
6. Do not commit secrets, generated database data or local environment files.
