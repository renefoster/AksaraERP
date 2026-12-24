# Isolation audit: migrations 00001-00006

Issue #10, 2026-12-24. Checked against a fresh `erp_test` database on PostgreSQL 16.
Migration 00007 (employees), which landed during the audit, is covered by the same tests;
the fixes are in 00008.

## Result

Every table has Row Level Security enabled and forced, and at least one policy. Both
views use `security_invoker`. The API role `erp_app` cannot get around the policies.
Two findings were fixed in `00008_isolation_audit.sql`; the rest are by design or left
for the owner to decide.

## How it is tested

`internal/db/isolation_test.go`:

- `TestIsolationCoversEveryTable` fails when a table has no entry in `fixtures`. A new
  migration therefore needs a fixture: the scope of the table, a seeded row and an insert
  from outside.
- `TestRowsStayInTheirTenantCompanyAndAccount` seeds a row of tenant A, company A1 or
  account 1 in every table and looks at it from other contexts: tenant B, another
  company of tenant A, tenant A without a company, both tenants after
  `db.OpenCompanies`, another account, another email, another domain, both websites,
  the worker and no context. Each must see none of the
  rows, update and delete none, and be refused when it inserts one.
- `TestAPIRoleCannotBypassIsolation` checks the role's attributes, ownership and
  privileges, and tries `row_security = off`, `SET ROLE`, disabling or dropping
  policies, `TRUNCATE` and `CREATE TABLE`.

## Table matrix

| Scope | Tables | Who sees a row |
|---|---|---|
| Tenant | tenants, companies, branches, members, roles, member_roles, invitations, tenant_plugins, company_plugins, audit_log, idempotency_keys, event_queue, site_domains | requests in that tenant |
| Company (`isolate_company`) | ledger_settings, ledger_accounts, cost_centers, journal_drafts, number_series, journals, journal_lines, recurring_journals, budgets, employees, employee_private, employment_contracts | requests in that tenant after `EnterCompany` |
| Account | accounts, account_passwords, account_mfa, sessions, password_resets | the account itself; accounts also by email during login and by colleagues |
| Worker | daily_runs | the worker only |

Exceptions, all intended: the worker also reads companies, company_plugins, event_queue
and idempotency_keys of every tenant; members of a tenant read the accounts of their
colleagues; an account reads its own memberships and their tenants; `site_domains` is
read by domain; after `db.OpenCompanies` a request reads the employees, and only the
employees, of every company of its tenant; the table owner reads the encrypted tables in
the `maintenance` context for `erp reencrypt` (the policy names `erp_owner`, so the API
role gains nothing).

## Findings

1. **Fixed: colleagues could read password hashes.** The `colleagues` policy on
   `accounts` lets every query in a tenant read the accounts of its members, and that
   table held `password_hash`, `failed_logins` and `locked_until`. No route returned
   them, but one faulty query would have. They moved to `account_passwords`, which only
   the account itself reads, as `account_mfa` did in 00006.
2. **Fixed: wider update rights than the API needs.** `erp_app` could update every
   column of `accounts` and `members`, so a faulty query could move a membership to
   another account or change an email address. Now only `accounts (name, updated_at)`
   and `members (active, updated_at)`.
3. **Confirmed: `erp_app` cannot bypass isolation.** Not a superuser, no `BYPASSRLS`,
   no role memberships, owns no tables or functions, cannot create objects, and has no
   `TRUNCATE`, `REFERENCES` or `TRIGGER` privilege. `SET row_security = off` makes
   queries fail instead of showing everything.
4. **By design: the API role chooses its own context.** Any role can call `set_config`,
   so the policies protect against a forgotten filter, not against SQL injection or code
   that enters another tenant on purpose. Keep entering contexts only through `db.Enter`,
   `db.EnterCompany` and `api.Ctx`, and never build SQL from request input.
5. **Open, owner to decide: `audit_log.company_id` has no foreign key.** It could hold
   a company of another tenant if code wrote one. The router writes the company of the
   request, so this is integrity, not a leak. A key with `NO ACTION` would stop deleting
   a company that has audit entries.
6. **Open, low: two ways to fail without a context.** Policies from 00001 and 00002
   (and `companies`, `company_plugins` in 00005) use `current_setting('app.tenant_id')`
   and raise an error when no tenant is set; later ones use `nullif(...)` and return no
   rows. Both fail closed. Worth making the same when those policies are next changed.
7. **Low: inactive memberships still show their tenant.** The `own` policy on `tenants`
   does not check `members.active`. `GET /v1/me/tenants` filters on it, so the API does
   not show them.
