# Plan: web UI

Status: 2026-12-24, U0 (design) approved, tokens written ([DESIGN.md](DESIGN.md)). No application code yet.

## Goal

A web app for the features the API already has, structured so that each new module adds its own screens. Users: owner, HR, bookkeeper, manager, employee.

## Proposed choices

| Topic | Proposal | Why |
|---|---|---|
| Framework | React with Vite, TypeScript | Everything is behind a login, so server rendering brings little. Same base as Brutal LMS. Next.js can still serve MyWebsite and Store later. |
| Libraries | React Router, TanStack Query and Table, Tailwind, Lucide icons | Already used in Rene's projects. |
| Place | `web/` in this repo | As planned in TECH-STACK.md. |
| Hosting | Static files on the same domain as the API | No CORS, one deployment. |
| Session | HttpOnly cookie, `SameSite=Strict`, plus an `Origin` check on writes | A script on the page cannot read it. Needs a small backend change; Bearer tokens stay for other clients. |
| Modules | One folder per module that registers its menu, routes and permissions | Menus follow `GET /access` and the plugins switched on for the company. The server still decides. |
| Language | English first, all text in one file per module so Indonesian can follow | Decided by Rene. |
| Formats | Indonesian by default: `Rp 1.250.000,00`, `24 Des 2026` or `24/12/2026`, week starts on Monday | Decided by Rene. The API keeps plain decimals and `YYYY-MM-DD`; only the display changes. |
| Look | Clean and minimal, tidy bento cards on a grid, professional. No neobrutalism | Decided by Rene; details are left to Claude. |

## Slices, each its own PR

- **U0 Design:** tokens, type scale, light and dark, and three sample screens (login, employee list, journal form). Rene approves before U1.
- **U1 Foundation:** `web/` project, API client (errors, `If-Match`, `Idempotency-Key`, 503 retry), cookie session in the backend, CI job.
- **U2 Entry:** login with two-factor, password reset, accept invitation, tenant and company switch, app frame with menu, own account.
- **U3 Administration:** companies, branches, members, invitations, roles, plugins, audit log.
- **U4 Employees:** employees, private data, contracts with warnings, "My data" and "My team".
- **U5 Accounting:** accounts, drafts and journals, periods, budgets, recurring journals, reports with Excel export.

After U4 the UI is usable for HR. From then on every new module, starting with 4C (leave and approvals), ships with its screens.

## Shared building blocks, built once

List with search, filter and paging; form with field errors from the API; detail page; confirm dialog; status badge; money and date fields; empty, loading, error and "changed by someone else" states.

## Rules

- Private data stays out of browser storage, URLs and logs, and is cleared on logout.
- Keyboard and screen reader use, WCAG 2.1 AA contrast. Works on a phone for employees; accounting is made for a laptop.
- Browser tests (Playwright) run against the real API, not mocks: one main path per slice, plus one refused permission.
- Not now: offline use, native apps, custom themes per tenant, a page builder, PDF.

## Risks

- **The API has no machine-readable description.** Types are written by hand; the browser tests catch differences. Generate an OpenAPI file if this starts to hurt.
- **Cookie sessions add cross-site request risk.** `careera` reviews U1.
- **Accounting screens are the largest part.** U5 can be split.

## Decisions

- By Rene (2026-12-24): language, formats and look, as in the table above.
- Not objected to, so taken as proposed: React with Vite, and the UI up to U4 before 4C. Rene can still change both before U1.
- Rene approved the U0 sample screens (https://claude.ai/artifact/S6VkQdgjdrVvExxnboGtXF, private to Rene): overview, login, employees and journal, plus dark and phone versions. Third version, based on a dashboard template Rene chose as the reference for look, colours and layout (own icons, content and code; nothing copied from it):
  - Grouped sidebar, search and company switch on top, white cards with a thin border on a light grey ground, Archivo.
  - Dark teal for main actions and normal values, orange for what needs attention soon, red only for problems, yellow dot for drafts, green dot for posted.
  - Kept from the second version: screens show what an action changes (budget, balances, contract end date) before it is saved.
