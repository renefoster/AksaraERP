# Plan 4B: Employee data, contracts, own and team access (AksaraERP)

## Roles
- Claude: orchestrator. Writes briefs, delegates each slice to the Claude subagent that Jev picks (`jev-lane-*`), reviews diffs, runs checks, merges.
- Claude subagent: writes the code, tests and docs for one slice. Does not commit, push or merge.
- Rene: approves this plan and every merge.

## Working from this plan
- This file is the source of truth for 4B; repository rules are in `AGENTS.md`.
- Each brief names the exact slice number. Tick the slice in Progress when it passes the checks; put open questions in "Questions".

## Gate before code
- [x] Official text of UU 27/2026 read (2026-12-24, jdih.kemnaker.go.id/peraturan/detail/3126), in force since 28 October 2026. Fixed-term: at most 2 years, 2 extensions of at most 1 year each (art. 82), notice 7 days before the end, no probation (art. 86), registration within 3 working days of signing (art. 87). It has no transition rule for contracts that were already running.
- [x] Rene approved the three access rules in slice 3 (2026-12-24).

## Slices, each its own PR from `main` on branch `feat/employees`
1. Migration `00007`: `employees` (basics only), `employee_private` (ID number, bank, encrypted with `secret.Text`), `employment_contracts` (start, end, type, effective-dated limits). Down migration included.
2. Employee CRUD through `internal/shared/crud`, `sensitive.` permissions for the private table, audit log hidden values.
3. Own and team access: a person reads their own record; a direct manager reads their team; HR reads all. Decided by Rene (2026-12-24): a person may also read their own private data (ID number, bank account), only with two-factor login; a direct manager never sees private data. Our safeguard, not a decision by Rene: linking a login (`member_id`) also needs `sensitive.employee_private.read` and two-factor login; this closes a way around the sensitive permission. Enforced in SQL and in the route, not only in the UI.
4. Contracts: create, extend, end, in the plugin `employees`. Permanent or fixed-term. Warn, do not refuse, when a fixed-term contract goes past the legal limits, because old and foreign contracts must be recordable too. The limits are one table in the code with an effective date: they are law, the same for every tenant.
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
- For contracts: compensation money at the end, registration with the ministry, reminders by email, own and team access.

## Questions

(none yet)

## Progress

- [x] 1 migration
- [x] 2 CRUD
- [x] 3 own/team access
- [x] 4 contracts
- [ ] 5 duplicate ID check
- [ ] 6 API docs (each slice documents its own endpoints in `docs/API.md`; this is the final check)
