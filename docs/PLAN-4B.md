# Plan 4B: Employee data, contracts, own and team access (AksaraERP)

## Roles
- Claude: orchestrator. Writes briefs, delegates each slice to the Claude subagent that Jev picks (`jev-lane-*`), reviews diffs, runs checks, merges.
- Claude subagent: writes the code, tests and docs for one slice. Does not commit, push or merge.
- Rene: approves this plan and every merge.

## Working from this plan
- This file is the source of truth for 4B; repository rules are in `AGENTS.md`.
- Each brief names the exact slice number. Tick the slice in Progress when it passes the checks; put open questions in "Questions".

## Gate before code
- Read the official text of UU 27/2026 (contract limit is 4 or 5 years, sources disagree). Until then, limits are settings with an effective date.
- [x] Rene approved the three access rules in slice 3 (2026-12-24).

## Slices, each its own PR from `main` on branch `feat/employees`
1. Migration `00007`: `employees` (basics only), `employee_private` (ID number, bank, encrypted with `secret.Text`), `employment_contracts` (start, end, type, effective-dated limits). Down migration included.
2. Employee CRUD through `internal/shared/crud`, `sensitive.` permissions for the private table, audit log hidden values.
3. Own and team access: a person reads their own record; a direct manager reads their team; HR reads all. Decided by Rene (2026-12-24): a person may also read their own private data (ID number, bank account), only with two-factor login; a direct manager never sees private data. Our safeguard, not a decision by Rene: linking a login (`member_id`) also needs `sensitive.employee_private.read` and two-factor login; this closes a way around the sensitive permission. Enforced in SQL and in the route, not only in the UI.
4. Contracts: create, renew, end; warn when a contract nears its legal limit; limit read from settings.
5. Duplicate check for encrypted ID numbers (open item from 4A), via a keyed hash column.
6. `docs/API.md` update.

## Checks per slice (Claude runs these, not the subagent's word)
- `go build`, `go vet`, `gofmt -l`, `go test -race ./...`.
- Migration down and up on the dev database.
- Tests that one tenant, and one non-manager, cannot read another person's record.
- Deliberate breakage of the access rule must fail a test.
- Security-sensitive slices (3 and 5) get a second review by `careera` before merge.

## Risks
- Access rules or encryption may be wrong. Mitigation: small slices, mutation checks, careera review on slices 3 and 5.

## Not in 4B
- Leave, approvals, attendance (4C, 4D), employee documents (waits for file storage), UI.

## Questions

(none yet)

## Progress

- [x] 1 migration
- [x] 2 CRUD
- [x] 3 own/team access
- [ ] 4 contracts
- [ ] 5 duplicate ID check
- [ ] 6 API docs (each slice documents its own endpoints in `docs/API.md`; this is the final check)
