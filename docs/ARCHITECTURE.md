# ERP Modular: architecture

Status: 2026-12-18. API only, no UI. Build steps 1 and 2 are in `backend/` (see [API.md](API.md)); the rest is a proposal. Replaces the earlier "ERPNext as backend" proposal.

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
- Items, customers and suppliers are shared between a tenant's companies; accounts, warehouses and ledgers belong to one company.

## Standard product (first estimate: about 50 tables)

- **Platform:** tenants, accounts, sessions, members, invitations, roles, plugins, audit log (built); plans and subscriptions later
- **Organisation:** companies, branches, fiscal years, periods, currencies, exchange rates, number series
- **Master data:** items, item groups, units, unit conversions, price lists, prices, parties (customer, supplier), addresses, contacts
- **Accounting:** accounts, journals and lines, GL entries, taxes, invoices and lines, payments and allocations, bank accounts
- **Stock:** warehouses, stock movements and lines, stock ledger, stock balances
- **Buying:** purchase orders, goods receipts
- **Selling:** quotations, sales orders, deliveries

## Plugins

CRM, Manufacturing, Projects, Assets, HR, Payroll (PPh 21, BPJS), Point of Sale, Quality, Support, and industry packs.

- Catalogue: in code (`internal/server`), with key, name and required plugins
- `tenant_plugins`: what the tenant has bought
- `company_plugins`: what each company has switched on

Rules:

- First-party code in the same repo, one folder per plugin with its own schema, routes and tests.
- All plugin tables are created for everyone by normal migrations. Installing is only a data change, so it is instant and needs no deployment.
- The API refuses a plugin that is off. Switching it off keeps the data.
- The core never imports a plugin. A plugin uses the core's services and events.
- A plugin cannot be switched off while another enabled plugin requires it.
- Extra fields per tenant: a validated `custom_fields` JSONB column, with definitions per tenant.

## Ledger rules

- Every posted journal balances; the database checks this at commit.
- Ledger rows are never updated or deleted. Cancelling writes reversing rows.
- Document, stock and journal are posted in one transaction. Retrying a request never posts twice.
- Nothing posts into a closed period.
- Money and quantity use `numeric`, never floating point.
- Stock valuation starts with moving average; FIFO comes later.

## Build order

1. Repo, PostgreSQL, migrations, tenant isolation with tests
2. Organisation, users, roles, plugin registry
3. Accounting core: accounts, journals, GL, periods, Indonesian chart of accounts
4. Items, warehouses, stock ledger, moving average
5. Buying and Selling, through to invoice and payment
6. First plugin: CRM (small, proves the plugin rules)
7. HR, then Payroll

Each step ends with a spec, tests and a working API. Step 5 is checked against the same scenarios in ERPNext (`reference/`).
