# Contributing

These rules apply to everyone who changes this repository, people and AI agents alike.

## Who merges

**Only the owner (renefoster) merges pull requests.** Open the pull request and wait,
even when it is approved and CI is green. Never merge your own pull request, push to
`main` directly or ask someone else to merge for you.

**Aturan merge:** hanya owner (renefoster) yang merge pull request. Buka PR, lalu tunggu
owner, walaupun sudah di-approve dan CI hijau.

## From issue to pull request

1. **Start from an issue.** Every change belongs to an issue in the current sprint
   milestone. If there is none, open one and wait until the owner puts it in a sprint.
2. **Branch from `main`.** Name the branch after its kind and subject, as earlier work
   did: `feat/accounting`, `security/data-protection`, `docs/go-toolchain-note`,
   `fix/...`.
3. **Keep it small.** One issue per pull request; split a large one into steps that each
   build, pass the tests and leave `main` usable.
4. **Write commits as sentences in the imperative:** "Add the journal engine", "Fix
   PostgreSQL setup in CI". Explain why in the body and end it with `Refs #n`.
5. **Open the pull request** with the template. Link the issue with `Closes #n`, fill in
   every section and tick only what you did.
6. **Wait for CI and the owner.** Fix what CI or the review finds with new commits on the
   same branch; do not force-push once the owner is reviewing.

## Before you open it

Follow [AGENTS.md](AGENTS.md) and [docs/AI-MAINTENANCE.md](docs/AI-MAINTENANCE.md). In short:

- From `backend/`: `gofmt -l .` prints nothing, and `go build ./...`, `go vet ./...` and
  `go test ./...` pass against PostgreSQL 16 set up with `backend/dev/init.sql`.
- Never edit a migration that is on `main`. Add the next numbered file.
- A new table gets forced Row Level Security and a fixture in
  `backend/internal/db/isolation_test.go` ([docs/RLS-AUDIT.md](docs/RLS-AUDIT.md)).
- A new encrypted column goes in `db.Encrypted` ([docs/KEY-ROTATION.md](docs/KEY-ROTATION.md)).
- API changes update `docs/API.md`; domain rules update the architecture or accounting docs.
- No secrets in the repository: no `.env`, no `DATA_KEY`, no passwords, no database dumps.

## Owner setup on GitHub

These settings are the owner's; they make the rules above hold without relying on
memory. In the repository's Settings, under Rules or Branches, protect `main` with:

- a pull request required before merging, so nobody pushes to `main` directly;
- the status check `backend` required and up to date with `main`;
- force pushes and deletion blocked;
- merging limited to the owner: either nobody else has write access (others work from
  forks or with triage access), or a ruleset that only the owner may bypass.

Check the result by opening a test pull request from another account: it must show that
merging is blocked for that account.
