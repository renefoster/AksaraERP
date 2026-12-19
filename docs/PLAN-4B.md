# Plan 4B: Employee data, contracts, own and team access (AksaraERP)

## Roles
- Claude: orchestrator only. Writes briefs, reviews diffs, runs checks, merges. Writes no product code.
- Copilot (free model): main programmer. Writes migrations, code, tests and docs, one slice at a time.
- Hermes (solar-mini-4-5-free): reviewer. Reads each Copilot slice diff and reports problems. Writes no product code.
- Rene: approves this plan and every merge. Applies to AksaraERP only.

## Sharing one plan between all three
- Source of truth is `docs/PLAN-4B.md` in the repo, copied from this file after approval.
- `AGENTS.md` at the repo root (Hermes reads it) and `.github/copilot-instructions.md` (Copilot reads it) both say: read `docs/PLAN-4B.md` and `docs/ARCHITECTURE.md` first, work only on your assigned slice.
- Progress lives in the plan file as a checklist. Copilot ticks the slice it finishes in the same PR.
- Open question for the workers go in a "Questions" section of that file, never in chat only.
- Claude pastes the exact slice number into each brief, so no worker guesses scope.

## Gate before code
- Read the official text of UU 27/2026 (contract limit is 4 or 5 years, sources disagree). Until then, limits are settings with an effective date.
- Rene approves the three access rules below.

## Slices, each its own PR from `main` on branch `feat/employees`
1. Migration `00007`: `employees` (basics only), `employee_private` (ID number, bank, encrypted with `secret.Text`), `employment_contracts` (start, end, type, effective-dated limits). Down migration included.
2. Employee CRUD through `internal/shared/crud`, `sensitive.` permissions for the private table, audit log hidden values.
3. Own and team access: a person reads their own record; a direct manager reads their team; HR reads all. Enforced in SQL and in the route, not only in the UI.
4. Contracts: create, renew, end; warn when a contract nears its legal limit; limit read from settings.
5. Duplicate check for encrypted ID numbers (open item from 4A), via a keyed hash column.
6. `docs/API.md` update.

## Checks per slice (Claude runs these, not the workers' word)
- `go build`, `go vet`, `gofmt -l`, `go test -race ./...`.
- Migration down and up on the dev database.
- Tests that one tenant, and one non-manager, cannot read another person's record.
- Deliberate breakage of the access rule must fail a test.
- Security-sensitive slices (3 and 5) get a second review by `careera` before merge.

## Risks
- A free small model may get access rules or encryption wrong. Mitigation: small slices, mutation checks, careera review.
- Reviewer misses bugs. Mitigation: Claude's own checks and careera on slices 3 and 5.

## Not in 4B
- Leave, approvals, attendance (4C, 4D), employee documents (waits for file storage), UI.

## Questions

(none yet)

## Progress

- [x] 1 migration
- [ ] 2 CRUD
- [ ] 3 own/team access
- [ ] 4 contracts
- [ ] 5 duplicate ID check
- [ ] 6 API docs
