# API

JSON over HTTP, base path `/v1`. Send `Authorization: Bearer <token>` on every call except `/auth/*`, and `X-Tenant-ID: <id>` on every call that works inside a tenant.

## Conventions

- **Lists** return `{"data": [...], "total": n}` and accept `limit` (50 by default, at most 200), `offset` and, where noted, `q` (text search) and filters. `/permissions`, `/plugins` and a user's roles return only `data`.
- **PATCH** changes only the fields you send. Unknown fields are refused. Send the record's `updated_at` in the `If-Match` header; if someone changed the record meanwhile you get 409 `changed` and must load it again. Only `PATCH /me` does not need it.
- **Idempotency-Key** header: accepted on every write inside a tenant, required where noted. Use a new random value per action and the same one when sending it again: the first answer comes back and nothing happens twice. Keys belong to one member and last seven days.
- **DELETE** works only for records nothing refers to; otherwise switch them off with `active: false`.
- **Errors** look like `{"error": {"code", "message", "fields"}}`.
  - 400 `bad_request`, `tenant_required`, `invalid_token`, `key_required`; 401 `unauthorized`; 404 `not_found`; 429 `rate_limited`
  - 403 `forbidden`, `not_a_member`, `tenant_suspended`, `plugin_disabled`
  - 409 `duplicate`, `in_use`, `already_member`, `last_owner`, `builtin_role`, `owner_scope`, `plugin_required`, `company_inactive`, `changed`, `key_reused`, `key_expired`
  - 422 `invalid` (see `fields`) or `invalid_reference`; 428 `version_required`
- Each request is one database transaction: it succeeds completely or changes nothing.

## Without a login

Limited to 20 calls per minute per client address.

- `POST /auth/login` with `email`, `password` returns `token` and `expires_at` (24 hours)
- `POST /auth/forgot-password` with `email`: always 204; sends a link when the account exists
- `POST /auth/reset-password` with `token`, `password`: ends all sessions
- `POST /auth/accept-invitation` with `token`, and for a new person also `name` and `password`. Returns `tenant_id`; log in afterwards.

## Own account

These need no tenant.

- `POST /auth/logout`
- `GET /me`, `PATCH /me` with `name`
- `PUT /me/password` with `current_password`, `new_password`; ends the other sessions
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

## Plugins

- `GET /companies/{company}/plugins`: `plugin.read`
- `PUT /companies/{company}/plugins/{plugin}`: switch on, `plugin.manage`
- `DELETE /companies/{company}/plugins/{plugin}`: switch off, keeps the data, `plugin.manage`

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
- Five wrong passwords lock the account for 15 minutes; a password reset unlocks.

## Public websites

`GET /v1/sites/{domain}/...`: no login, only published data, limited to 300 calls per minute per client address. An unknown domain, suspended tenant, inactive company or switched-off plugin gives 404. No module uses it yet.

## Operator commands

For the platform owner, with the database owner's connection:

`erp create-tenant`, `suspend-tenant`, `resume-tenant`, `grant-plugin`, `revoke-plugin`. Run `erp` to see the options.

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

Shared packages: `internal/shared/api` (routing, permissions, errors, validation, audit), `internal/shared/crud`, `internal/shared/mail`, `internal/db`, `internal/db/dbtest`.
