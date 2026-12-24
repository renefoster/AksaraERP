# Copilot repository instructions

Use `AGENTS.md` and `docs/AI-MAINTENANCE.md` as the source of repository
guidelines.

Before implementation, locate the existing module, shared helper or test that
already implements the requested behavior. Prefer extending those abstractions
over creating a parallel pattern.

For Go changes:

- Run commands in `backend/`.
- Build with `go build ./...`.
- Check with `go vet ./...`.
- Test with `go test -race ./...`; tests need PostgreSQL and wipe the `erp_test`
  database.
- Format changed Go files with `gofmt -w`.
- Keep plain SQL explicit and parameterized.
- Treat tenant RLS, company RLS, idempotency and audit behavior as acceptance
  criteria for every new mutation.

Do not modify migration history after release. Add a new numbered SQL migration
instead.
