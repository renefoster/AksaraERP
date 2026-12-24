# Tech stack

Updated 2026-12-18. **In use** = in the repo now. **Decided** = chosen by Rene. **Proposed** = open until the step that needs it.

## Shape

- **Monorepo**: `backend/` (Go), `web/` (UI, later), `docs/`, `reference/` (ERPNext for comparison). Proposed, repo laid out this way.
- **Modular monolith**: one Go application split into modules, not microservices. A sale must post invoice, stock and journal in one transaction. A heavy module can become a separate worker later. Proposed, foundation built this way.

## Backend

- **Go 1.27**. Decided, in use.
- **HTTP**: standard library `net/http`, no framework. In use.
- **Database access**: `pgx` v5, plain SQL. In use.
- **Migrations**: `goose` v3, SQL files embedded in the binary (`erp migrate`). In use.
- **CRUD**: our own generic `crud` package; special queries in plain SQL. In use. `sqlc` only if plain SQL becomes a burden.
- **Decimals**: `numeric` in PostgreSQL, `shopspring/decimal` in Go, never `float64`; strings in JSON. In use.
- **API contract**: OpenAPI, which also generates the TypeScript types for the UI. Proposed.
- **Login**: server-side sessions with bearer tokens, passwords hashed with Argon2id. In use.
- **Email**: SMTP from the standard library, so any provider works; printed to the log in development. In use, not yet tried with a real SMTP server.
- **Background jobs**: the `event_queue` table in PostgreSQL, read by a worker inside `erp serve`, no Redis. In use.
- **Tests**: Go's `testing` against a real PostgreSQL, no mocked database. In use.

## Database

- **PostgreSQL 16**. PostgreSQL decided; version 16 in use locally. Needs the extension `btree_gist`, which the migrations install; `erp_owner` must own the database or have `CREATE` on it.
- **Tenant isolation**: one database, `tenant_id` on every business table, forced Row Level Security, foreign keys that include the tenant. In use.
- **Three roles**: `erp_owner` runs migrations, `erp_app` serves the API. Neither can bypass isolation. `erp_backup` only reads, for backups ([BACKUP.md](BACKUP.md)). In use.

## Frontend

- **Node.js** based UI that talks to the backend only through the API. Decided.
- **Framework**: Next.js or React with Vite. Open, chosen when UI work starts.

## Operations

- **Local**: Podman with podman-compose. In use.
- **Hosting, CI, file storage, email provider, payments**: open.
