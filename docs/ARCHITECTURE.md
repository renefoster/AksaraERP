# AksaraERP: architecture

Status: 2026-12-24. API only, no UI. Build steps 1, 2, 2.5, 3, 4A and 4B are in `backend/` (see [API.md](API.md)); the rest is a proposal. Replaces the earlier "ERPNext as backend" proposal.

## Goal (Rene, 2026-12-18)

Our own ERP, structured like ERPNext but rewritten: multi-tenant SaaS on PostgreSQL. Any line of business, several companies per customer, a basic standard product, everything else as plug-and-play plugins. Backend and database first.

## Stack

Go and PostgreSQL, with a Node.js UI later. One repo and one application split into modules. Details and status of each choice: [TECH-STACK.md](TECH-STACK.md).

## What we take from ERPNext

ERPNext v16 has 535 DocTypes (191 in Accounts, 77 in Stock). We take the concepts, not the size.

- **Keep:** document life cycle (draft, submitted, cancelled), append-only general and stock ledgers, party model, item and warehouse trees, document chain from order to payment.
- **Change:** real foreign keys and constraints, tenant isolation in the database, fewer tables, plugins with clear boundaries.
- **Drop:** runtime-defined tables, the Desk UI, regional code for other countries.

**License:** ERPNext is GPLv3. Translating its code line by line makes our code a derivative work. So: learn behaviour from the documentation, the data model and a running instance; write our own specification; write code and tests from that. Never copy or port source files. Get legal advice before selling an on-premise copy.

## Tenancy

- Tenant (the SaaS customer) → Companies (legal entities) → Branches and warehouses.
- One database. Every business table has `tenant_id`, protected by PostgreSQL Row Level Security.
- Ledgers and transactions also have `company_id`. Foreign keys include `tenant_id`, so a row can never point at another tenant's data.
- An account is one person and can be a member of several tenants. Roles belong to the membership and cover the whole tenant or one company.
- A request has one database context at a time: an account or a tenant, never both, so access in two tenants never mixes.
- API connections, also the worker's, wait at most 5 s for a lock, run a statement for at most 30 s and may idle in a transaction for 60 s (`db.NewAPIPool`; a value in `DATABASE_URL` wins). A request gets 45 s in total. Migrations and operator commands have no limits.
- Items, customers and suppliers are shared between a tenant's companies; accounts, warehouses and ledgers belong to one company.

## Core, basic modules and optional modules (Rene, 2026-12-18)

- **Core** is always on and used by every module:
  - Platform: tenants, accounts, sessions, members, invitations, roles, plugins, audit log (built); plans and subscriptions later
  - Organisation: companies, branches (built); fiscal years, periods, currencies, exchange rates, number series
  - Master data: items, units, price lists, parties (customer, supplier), addresses, contacts
  - Employee basics: name, position, branch, status. Nothing private.
  - Engines: journals and general ledger, stock ledger and valuation, tax calculation
  - Buying and selling documents
- **Basic modules** come with the standard product: Accounting (reports, reconciliation, closing), Employee Management, Payroll, Asset Management.
- **Optional modules:** advanced Inventory, Tax reporting, POS, Maintenance, MyWebsite, Store, Booking, and later CRM, Manufacturing, Projects and others.

Basic journals are posted even when the Accounting module is off, so its history is complete when it is switched on. Dependencies go one way: Payroll and Assets post to the journal engine, which knows neither.

MyWebsite gives each company one website. Store and Booking are separate modules that require it; Store uses the same items, prices and stock as POS.

## Modules (plugins)

- Catalogue: in code (`internal/server`), with key, name, required plugins, and whether it is part of the standard product
- `tenant_plugins`: what the tenant has bought
- `company_plugins`: what each company has switched on

Rules:

- Our own code in the same repo, one folder per plugin in `internal/plugins` with its own routes and tests. No uploaded third-party code.
- Migrations of all plugins are one sequence and create the tables for everyone. Installing is only a data change, so it is instant and needs no deployment.
- Everything a plugin registers is bound to it automatically: routes, listeners and public pages stop when the plugin is off. Switching it off keeps the data.
- The core never imports a plugin; a test checks this. A plugin uses the core's services and events.
- A plugin cannot be switched off while another enabled plugin requires it.
- Extra fields per tenant: a validated `custom_fields` JSONB column, with definitions per tenant.

### Events

Modules work together through `api.Event` (`internal/shared/api/events.go`):

- **InTx** listeners run in the publisher's transaction. If one fails, everything is undone. Use it for postings.
- **Later** listeners run in the worker after the commit, from the `event_queue` table, and again until they succeed (after 1 minute, then up to 1 hour apart). Database changes happen exactly once; email or calls to other systems can happen twice, so they need their own protection.
- **`api.Daily`** is a core event for daily work such as recurring journals and reminders. It comes once a day, after midnight in Jakarta, to every active company that has the module switched on. Listeners must handle everything due up to that day: days without a running server are skipped, and a new day replaces one that is still waiting.
- The worker may read the queue, old idempotency keys and which companies use a module, of all tenants. For everything else it enters the tenant and company of the event.
- While a plugin is off, new events skip it and events already queued for it wait.
- Payloads hold ids, never private data.

## Private data

- Salaries, ID numbers, bank accounts and similar go in their own tables, never in employee basics.
- Their entity name starts with `sensitive.` (for example `sensitive.salary`). Then only Owner has the permissions by itself; Administrator and Viewer do not, and nobody can hand them out without holding them. The audit log records which fields changed, not the values.
- Ledger tables and tables with personal data call `isolate_company` in their migration, other tables `isolate_tenant`. With `isolate_company` the database shows no rows until the request has been allowed into that company. The one exception is a table with a policy `all_companies` (now only `employees`, for own and team access): after `db.OpenCompanies` it can be read across the tenant's companies, and the query itself must limit the rows.
- Payroll posts totals per account, not per person.
- Routes with a `sensitive.` permission, or with `NeedsMFA` (a person's own private data), need a session with two-factor login (TOTP). Never return private data from any other route.
- Private columns are `bytea` and use `secret.Text` (`internal/shared/secret`): AES-256-GCM with the key in `DATA_KEY`. They cannot be searched, filtered, sorted or unique, and the entity must be `sensitive.`. `crud.Store` binds each value to its table, column, tenant and record id: a value copied elsewhere in the database does not open and the request fails with 500. Outside a store `secret.Text` cannot be written or read. Renaming such a table or column needs a re-encryption.
- To refuse duplicates of a private value, store a keyed hash (`secret.Fingerprint`) in a second column with a unique constraint, and write it through `crud.Store.Derived`, so value and hash always change together. The hash input holds a purpose, the tenant and the company, so equal values cannot be matched between companies. Now only `employee_private.id_number_hash`. Whoever has both `DATA_KEY` and the database can test numbers against it; without the key they cannot. Never show or log it.
- Saved answers for an `Idempotency-Key` are encrypted too, and kept for seven days. So a member who sends the same `PATCH` of private data again gets their own earlier answer back, even after `.read` was withdrawn.
- `DATA_KEY` is never stored in the database or its backups. Without it the encrypted data is lost, so keep a copy elsewhere. Each value records its key version; `erp reencrypt` re-encrypts the values and recomputes the hashes with a new key ([KEY-ROTATION.md](KEY-ROTATION.md)). Every encrypted column, and the hash made from it, is listed in `db.Encrypted`.

## Public websites

- Routes with scope `Site` need no login. The domain in the path finds the company through `site_domains`.
- They run in the database context `app.site`, where the tenant's own tables show nothing. A table opts in with a policy for published rows:

```sql
CREATE POLICY published ON pages FOR SELECT USING (published
    AND tenant_id = nullif(current_setting('app.site', true), '')::uuid
    AND company_id = nullif(current_setting('app.company_id', true), '')::uuid);
```

- GET only for now. Contact forms, checkout and booking need public writes, which come with those modules.
- MyWebsite must prove that a tenant owns a domain before it writes to `site_domains`.
- Customers get their own login, separate from staff accounts. Websites run on a different domain than the ERP, and pages are built from blocks, not free HTML or scripts.

## Ledger rules

- Every posted journal balances; the database checks this at commit.
- Ledger rows are never updated or deleted. Cancelling writes reversing rows.
- Document, stock and journal are posted in one transaction. Routes that post set `NeedsKey`, so sending a request again never posts twice.
- Nothing posts into a closed period.
- Money and quantity use `numeric`, never floating point.
- Stock valuation starts with moving average; FIFO comes later.

## Build order

1. Repo, PostgreSQL, migrations, tenant isolation with tests
2. Organisation, users, roles, plugin registry
   - 2.5. Module foundation: events, worker, idempotency, versions, private data, public sites
3. Journal engine and basic Accounting: accounts, journals, GL, periods, Indonesian chart of accounts
4. Employee basics and Employee Management
   - 4A. Data protection: encrypted columns, two-factor login
   - 4B. Employee data, contracts, own and team access
   - 4C. Leave and approvals
   - 4D. Attendance and overtime
5. Asset Management (small, proves that a module can post journals)
6. Items, warehouses, stock ledger, moving average
7. Buying and Selling, through to invoice and payment
8. Payroll (PPh 21, BPJS); moves before step 6 if the first customers need HR more than stock
9. MyWebsite, then Store and Booking

Each step ends with a spec, tests and a working API. Step 7 is checked against the same scenarios in ERPNext (`reference/`).
