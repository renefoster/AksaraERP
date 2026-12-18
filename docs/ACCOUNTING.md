# Journal engine and Accounting module

Status: 2026-12-18, build step 3. Design rules for both parts; endpoints are in [API.md](API.md#accounting).

## Two parts

- **Journal engine** (`internal/ledger`, core, always on): accounts, journals, numbering, closed periods. It has no routes. Modules call `ledger.Post` and `ledger.Reverse` inside their own transaction.
- **Accounting** (`internal/plugins/accounting`, basic module): manual journals and drafts, accounts, cost centers, closing and reopening, reports.

Every company gets its chart of accounts when it is created, so modules can post before Accounting is switched on.

## Indonesian standards

**An accountant must review the chart and the reports before real use.** We checked which standards apply, not the full text of each one.

- **SAK EP** (private entities, replaced SAK ETAP on 1 January 2025): balance sheet, profit and loss with other comprehensive income, changes in equity, cash flow.
- **SAK EMKM** (micro, small and medium): at least balance sheet, profit and loss, and notes. The same reports; leave out what is not needed.
- **PSAK 118** (replaces PSAK 201 for financial years from 1 January 2027): profit and loss in operating, investing, financing, tax and discontinued categories, with operating profit and profit before financing and tax as subtotals. The account categories follow this, and the report also gives gross profit and profit before tax.
- **Bookkeeping rules (UU KUP article 28):** books are kept for ten years. Journals cannot be deleted at all. Books are in Indonesian and rupiah unless the tax office allows otherwise, so accounts start with Indonesian names and the base currency is IDR by default.
- The notes to the financial statements (CALK) are written outside the system.

## Accounts

- The `category` decides where an account appears in the reports and cannot change later.
- A **heading** groups accounts of the same category, to any depth, and is never posted to. Reports show it with the sum of what is below it.
- A `role`, such as `receivable` or `sales`, is how modules find an account. A company can give the role to its own account of the same category.
- `cash_flow` puts an account in `cash`, `operating`, `investing` or `financing`. Empty follows the heading above it, then the category, so a new bank account under "Kas dan Setara Kas" counts as cash. This is how a company chooses, for example, to show interest paid under financing.
- The starting chart is our own list, not an official one, and every part of it can be changed.

## Journals

- Never changed or deleted once posted: a mistake is corrected with a reversing journal, once per journal.
- **Drafts** are not in the books, may be out of balance and can be edited. Writing drafts and posting are separate permissions, so a second person can check.
- Every line is a debit or a credit in the company's base currency, with at most two decimals. Debit equals credit.
- A line can also have a branch, a cost center (department, project) and the original amount in another currency.
- Each document (`source` + `source_id`) can be posted once.
- A module's journal can only be reversed by that module, so document and ledger stay equal.
- Numbers (`JRN-2026-000001`) have no gaps. Posting therefore happens one at a time per company and year.

The database itself enforces balance, the closed period, "never changed or deleted" and company isolation, so a bug in a module cannot break the books.

## Periods

- A company has one date, `closed_until`. Nothing posts on or before it.
- Reopening is a separate permission from closing, and both are in the audit log.
- **Do not post a year-end closing journal.** The balance sheet adds the profit of earlier years by itself and shows this year's profit separately. The first month of the fiscal year is a setting per company.

## Recurring journals

- A template with a start date and "every 1 to 12 months". On each date the worker makes a **draft**, shortly after midnight in Jakarta; a person checks and posts it. One that starts today makes its first draft the next night.
- Dates count from the start date, so a journal of the 31st falls on the last day of shorter months.
- Days on which the server was down are caught up, and so are the dates missed while a recurring journal was switched off; delete the drafts you do not need. A start more than a year ago is refused.
- The start date and the interval cannot change; make another one instead.

## Budgets

- One amount per income or cost account, month and, optionally, cost center. Amounts are positive on the normal side of the account. Zero removes the amount.
- The budget report compares them with the books. Without a cost center it adds up all cost centers and the company-wide budget, so do not budget the same cost in both.

## Reports

Trial balance, general ledger, profit and loss (also per branch or cost center), balance sheet, cash flow (indirect method), changes in equity. The balance sheet and cash flow check themselves and fail instead of showing wrong totals.

- **Comparative column:** profit and loss, balance sheet and cash flow can show a second period next to the first.
- **Excel:** every report can be downloaded as an Excel file, with Indonesian labels. Amounts are numbers, and text is never read as a formula.

Cash flow classifies whole accounts, not single journals. Buying an asset on credit, for example, still appears as investing with the payable under operating, and needs a correction by the accountant.

## Not built yet

- With payments: bank reconciliation, receivables and payables per customer and supplier with ageing, revaluation of foreign currency
- Export to PDF: with the UI, which decides the layout
- Comparative column for the trial balance, general ledger and changes in equity
- Taxes (PPN, PPh, e-Faktur): Tax module
- Consolidation of several companies
- Stored balances: reports add up all lines; add monthly totals when that becomes slow
