# Instructions for coding agents (Hermes, Copilot)

- Read `docs/PLAN-4B.md` and `docs/ARCHITECTURE.md` before anything else.
- Work only on the slice named in your brief. Do not touch other slices or unrelated files.
- Reuse `internal/shared/api` and `internal/shared/crud`. Private data uses `secret.Text` and `sensitive.` permissions.
- Before you finish run, from `backend/`: `go build ./... && go vet ./... && gofmt -l . && go test -race ./...`. Report the real output.
- Tick your slice in `docs/PLAN-4B.md`. Put questions in its "Questions" section.
- Do not commit, push or merge. The orchestrator (Claude) reviews and merges.
