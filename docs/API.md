# API

JSON over HTTP, base path `/v1`. Send `Authorization: Bearer <token>` on every call except `/auth/*`, and `X-Tenant-ID: <id>` on every call that works inside a tenant.

## Conventions

- **Lists** return `{"data": [...], "total": n}` and accept `limit` (50 by default, at most 200), `offset` and, where noted, `q` (text search) and filters. `/permissions`, `/plugins` and a user's roles return only `data`.
- **PATCH** changes only the fields you send. Unknown fields are refused. Send the record's `updated_at` in the `If-Match` header; if someone changed the record meanwhile you get 409 `changed` and must load it again. Only `PATCH /me` and the accounting settings do not need it.
- **Idempotency-Key** header: accepted on every write inside a tenant, required where noted. Use a new random value per action and the same one when sending it again: the first answer comes back and nothing happens twice. Keys belong to one member and last seven days.
- **DELETE** works only for records nothing refers to; otherwise switch them off with `active: false`.
- **Errors** look like `{"error": {"code", "message", "fields"}}`.
  - 400 `bad_request`, `tenant_required`, `invalid_token`, `key_required`; 401 `unauthorized`, and `mfa_required` at login; 404 `not_found`; 429 `rate_limited`
  - 403 `forbidden`, `not_a_member`, `tenant_suspended`, `plugin_disabled`, `wrong_credentials`, `mfa_required` (private data without two-factor login)
  - 409 `duplicate`, `in_use`, `already_member`, `last_owner`, `builtin_role`, `owner_scope`, `plugin_required`, `company_inactive`, `changed`, `key_reused`, `key_expired`, `mfa_enabled`, `mfa_not_started`, `overlap`
  - 422 `invalid` (see `fields`) or `invalid_reference`; 428 `version_required`
  - 503 `busy`: a lock, a query or the whole request took too long. Wait the seconds in `Retry-After`, then send it again; writes with the same `Idempotency-Key`, because in the rare case that time ran out during the final commit the change may have been saved.
- Each request is one database transaction: it succeeds completely or changes nothing.

## Without a login

Limited to 20 calls per minute per client address.

- `POST /auth/login` with `email`, `password` returns `token` and `expires_at` (24 hours). With two-factor login on, the right password alone gives 401 `mfa_required`: send it again with `code`.
- `POST /auth/forgot-password` with `email`: always 204; sends a link when the account exists
- `POST /auth/reset-password` with `token`, `password`: ends all sessions
- `POST /auth/accept-invitation` with `token`, and for a new person also `name` and `password`. Returns `tenant_id`; log in afterwards.

## Own account

These need no tenant.

- `POST /auth/logout`
- `GET /me`, `PATCH /me` with `name`. `mfa` says whether two-factor login is on.
- `PUT /me/password` with `current_password`, `new_password`; ends the other sessions
- `POST /me/mfa` with `password`: start two-factor login. Returns `secret` and `url`; show `url` as a QR code for an authenticator app.
- `POST /me/mfa/confirm` with `code`: switches it on and ends the other sessions. Wrong codes count towards the lockout.
- `POST /me/mfa/disable` with `password`, `code`
- `GET /me/tenants`: the tenants to choose from

## Tenant

- `GET /access`: the caller's member id, roles and effective permissions in this tenant. No permission needed.
- `GET /tenant`: `tenant.read`
- `PATCH /tenant` with `name`: `tenant.update`

## Members

A member is an account's place in one tenant. Filters: `q`, `active`.

- `GET /members`, `GET /members/{id}`: `member.read`
- `PATCH /members/{id}` with `active`: `member.update`. This is how you remove someone; there is no delete, so the audit log stays complete.
- `GET /members/{id}/roles`: `member.read`
- `PUT /members/{id}/roles` with `{"data": [{"role_id", "company_id"}]}`: `member.assign_roles`. Replaces all roles. Without `company_id` the role covers the whole tenant.

## Invitations

- `GET /invitations`: `invitation.read`. Filter: `q`.
- `POST /invitations` with `email`, `role_id`, `company_id`: `invitation.create`. Valid for seven days. Inviting the same email again replaces the old link.
- `DELETE /invitations/{id}`: withdraw, `invitation.delete`

## Roles

Filter: `q`.

- `GET /permissions`: every permission that exists, `role.read`
- `GET /roles`, `GET /roles/{id}`: `role.read`
- `POST /roles` with `name`, `description`, `permissions`: `role.create`
- `PATCH /roles/{id}`: `role.update`
- `DELETE /roles/{id}`: `role.delete`

## Companies and branches

Filters: `q`, `active`.

- `GET /companies`, `GET /companies/{company}`: `company.read`. The list shows only companies you may read.
- `POST /companies` with `code`, `name`, `base_currency`, `active`: `company.create`
- `PATCH /companies/{company}`: `company.update`. `base_currency` is fixed after creation.
- `DELETE /companies/{company}`: `company.delete`
- `/companies/{company}/branches` and `/branches/{id}`: the same five operations with `branch.read`, `branch.create`, `branch.update`, `branch.delete`

## Employees

- `/companies/{company}/employees` and `/employees/{id}`: the five standard operations with `employee.*`. Fields `name`, `position`, `branch_id` (a branch of this company), `status` (`active` by default, or `inactive`), and two that may be null: `member_id` (the person's login; at most one employee per member in a company; setting or changing it also needs `sensitive.employee_private.read` and two-factor login, because that person can then read the private data, while clearing it does not) and `manager_id` (the direct manager, another employee of this company). Filters: `q` (name and position), `status`, `branch_id`, `manager_id`. Never contains private data. An employee who manages others, or has private data or contracts, cannot be deleted (409 `in_use`); set `status` to `inactive`.

These two need only membership of the tenant and cover all its companies, inactive ones too. They take the same filters and show the same fields, never private data:

- `GET /my/employees`: the caller's own employee records
- `GET /my/team`: employees whose direct manager is the caller, through an active employee record; not the reports of reports

Private data needs the plugin `employees` (Employee Management), which new tenants have switched on in their first company, and two-factor login. Each employee has at most one record, and its `id` is the employee's id.

- `GET`, `POST`, `PATCH`, `DELETE /companies/{company}/employees/{id}/private`: `sensitive.employee_private.read`, `.create`, `.update`, `.delete`. `PATCH` also needs `.read`, because it answers with the whole record. Fields `id_number`, `bank_account`: 1 to 100 characters, or null. 404 when there is no record yet; a second `POST` gives 409 `duplicate`, and one for an unknown employee 422 `invalid_reference`. Two employees of one company cannot have the same `id_number`: 409 `duplicate` with `fields.id_number`, which does not say who has it. Case, spaces and punctuation do not count in this comparison, so a number needs at least one letter or digit; it is stored as typed. `bank_account` may be shared.
- `GET /my/employees/{id}/private`: the caller's own private data, read only, no permission needed. 404 for anyone else's record, also for the direct manager.

Employment contracts also need the plugin `employees`. One record is one term; an extension is a new record. Never put pay or private data in them.

- `/companies/{company}/employment-contracts` and `/employment-contracts/{id}`: the five standard operations with `employment_contract.*`. Fields:
  - `employee_id`, `kind` (`permanent` or `fixed_term`) and `extends_id` (the contract this one extends, or null) are fixed after creation.
  - `start_date`, `end_date`: `YYYY-MM-DD`. A fixed-term contract needs an end date, a permanent one has none. The end date is the last day.
  - `ended_on`, `end_reason` (`resigned`, `mutual_agreement`, `dismissed`, `deceased` or `other`): the last day and the reason of an early end, within the term. Set both with `PATCH` to end a contract early; set both to null to undo it.
  - `warnings`: read only, see below.
- Filters: `employee_id`, `kind`, and `ending_before=YYYY-MM-DD`: fixed-term contracts whose end date is before that day, also those already past, that did not end early and have no extension. The law asks for written notice of an extension at least 7 days before the end.
- An extension is fixed-term, for the same employee, and starts the day after the contract it extends ends. That contract must be fixed-term, without `ended_on`, and can be extended once (409 `duplicate`).
- A contract with an extension cannot be changed or deleted (409 `in_use`); delete the extension first.
- Contracts of one employee never overlap (409 `overlap`). `ended_on` counts as the end when it is set.
- `warnings` lists where a fixed-term contract goes past the legal limits (UU 27/2026, art. 82). It never refuses anything, is computed for each answer and never stored:
  - `term_too_long`: a first term of more than 2 years
  - `extension_too_long`: an extension of more than 1 year
  - `too_many_extensions`: the third extension or a later one
  - The agreed `end_date` counts, also after an early end. Two years from 2027-01-01 end on 2028-12-31 at the latest.
  - A contract that starts before 2026-10-28 gets no warnings, because the law has no transition rule. An extension that starts on or after that day is judged by its own length, and all earlier extensions count.

## Plugins

- `GET /companies/{company}/plugins`: `plugin.read`
- `PUT /companies/{company}/plugins/{plugin}`: switch on, `plugin.manage`
- `DELETE /companies/{company}/plugins/{plugin}`: switch off, keeps the data, `plugin.manage`

## Accounting

All under `/companies/{company}/accounting`, needs the plugin `accounting`, which new tenants have switched on in their first company. Rules: [ACCOUNTING.md](ACCOUNTING.md). Amounts are strings such as `"1500.5"`; numbers are accepted too. Dates are `YYYY-MM-DD`.

- `/accounts`: the five standard operations with `ledger_account.*`. Fields `code`, `name`, `category`, `heading`, `parent_id`, `cash_flow`, `active`. Filters: `q`, `category`, `role`, `active`, `heading`, `parent_id`. `category` and `heading` cannot change.
- `PUT /roles/{role}` with `account_id`: `ledger_account.update`
- `/cost-centers`: the five standard operations with `cost_center.*`. Fields `code`, `name`, `active`.
- `/journal-drafts`: the five standard operations with `journal_draft.*`. Fields `date`, `description`, `lines`.
- `/recurring-journals`: the five standard operations with `recurring_journal.*`. Fields `description`, `lines`, `start_date`, `every_months`, `end_date`, `active`. Makes drafts; `made` and `next_date` show the progress.
- `GET /budgets` with `from`, `to` (months such as `2026-01`): `budget.read`. `PUT /budgets`: `budget.update`, body `{"data": [{"account_id", "cost_center_id", "month", "amount"}]}`. Saves the given amounts and leaves the others; zero removes one.
- `POST /journal-drafts/{id}/post`: `journal.post`, needs an Idempotency-Key. Returns the journal; the draft is gone.
- `GET /journals`, `GET /journals/{id}`: `journal.read`. Filters: `q`, `from`, `to`, `source`, `source_id`. Only a single journal has `lines`.
- `POST /journals` with `date`, `description`, `lines`: `journal.post`, needs an Idempotency-Key
  - A line has `account_id` or `role`, `debit` or `credit`, and optionally `memo`, `branch_id`, `cost_center_id`, `currency` with `foreign_amount`.
- `POST /journals/{id}/reverse` with `date`, `description`: `journal.reverse`, needs an Idempotency-Key
- `GET /settings`: `accounting_settings.read`. `PATCH /settings` with `fiscal_start_month`: `accounting_settings.update`, no `If-Match` needed.
- `POST /close` with `until`: `accounting_period.close`
- `POST /reopen` with an earlier `until`, or null to open everything: `accounting_period.reopen`
- Reports, all `accounting_report.read`:
  - `GET /reports/trial-balance`, `/reports/cash-flow`, `/reports/equity-changes` with `from`, `to`
  - `GET /reports/general-ledger` with `account_id`, `from`, `to`, `limit`, `offset`
  - `GET /reports/profit-loss` with `from`, `to`, and optionally `branch_id`, `cost_center_id`
  - `GET /reports/balance-sheet` with `date`
  - `GET /reports/budget` with `from`, `to` (months), and optionally `cost_center_id`
  - Comparative column: `compare_from` and `compare_to` for profit-loss and cash-flow, `compare_date` for balance-sheet. Rows then have `previous`, sections `previous_total`, and `previous` holds the totals.
  - `format=xlsx` on any report returns an Excel file
- Conflicts (409): `period_closed`, `other_source`, `already_reversed`, `is_reversal`, `wrong_category`, `has_role`, `account_unusable`

## Audit log

- `GET /audit-log`: `audit.read`. Filters: `entity`, `entity_id`, `member_id`, `company_id`, `action`, `actor`.
- `actor` is `member`, `customer` or `system`; `member_id` is set only for `member`. Values of private data are shown as `[hidden]`.

## Access rules

- One account can belong to several tenants, with different roles in each.
- Built-in roles, which cannot be changed: **Owner** (everything), **Administrator** (everything except managing owners and `sensitive.` permissions), **Viewer** (every `.read` that is not `sensitive.`). They include new modules automatically.
- A tenant can switch a membership off, but can never change a person's name, email or password.
- Nobody can give, edit or take over more access than they have themselves.
- A tenant always keeps at least one active owner.
- Members, invitations, roles and the audit log need a role that covers the whole tenant.
- An inactive company is read-only.
- Permissions that start with `sensitive.` also need a session with two-factor login, for owners too. Everyone else may switch it on.
- Five wrong passwords or codes lock the account for 15 minutes. A password reset unlocks, except with two-factor login. A code works once.
- A tenant cannot switch off someone's two-factor login. After a lost phone the operator runs `erp reset-mfa`.

## Public websites

`GET /v1/sites/{domain}/...`: no login, only published data, limited to 300 calls per minute per client address. An unknown domain, suspended tenant, inactive company or switched-off plugin gives 404. No module uses it yet.

## Operator commands

For the platform owner, with the database owner's connection:

`erp create-tenant`, `suspend-tenant`, `resume-tenant`, `grant-plugin`, `revoke-plugin`, `reset-mfa`. Run `erp` to see the options.

## Adding a module

Describe the record and its input as structs, then register it. This gives list, get, create, update and delete with permissions, validation, paging, company scope and audit (see `internal/org/org.go`):

```go
branches := &crud.Store[Branch, BranchInput, *BranchInput]{
	Entity: "branch", Table: "branches", Order: "code", Search: []string{"code", "name"},
}
branches.Register(r, "/v1/companies/{company}/branches", api.Route{Scope: api.Company})
```

A plugin registers the same way, through the router it is given. To react to another module, listen to its event (rules in [ARCHITECTURE.md](ARCHITECTURE.md#modules-plugins), working example in `internal/server/modules_test.go`):

```go
var Sold = api.Event[Sale]{Name: "pos.sold"}          // in the module that owns it
err := Sold.Publish(c, sale)

pos.Sold.InTx(r, postJournal)                         // in the module that listens
pos.Sold.Later(r, updateReport)
```

Shared packages: `internal/shared/api` (routing, permissions, errors, validation, audit), `internal/shared/crud`, `internal/shared/secret` (encrypted columns), `internal/shared/mail`, `internal/db`, `internal/db/dbtest`.
