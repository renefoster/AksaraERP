-- +goose Up
ALTER TABLE tenants
    ADD COLUMN slug   text NOT NULL UNIQUE CHECK (slug ~ '^[a-z0-9][a-z0-9-]{1,62}$'),
    ADD COLUMN active boolean NOT NULL DEFAULT true,
    ADD COLUMN updated_at timestamptz NOT NULL DEFAULT now();
ALTER TABLE companies
    ADD COLUMN active     boolean NOT NULL DEFAULT true,
    ADD COLUMN updated_at timestamptz NOT NULL DEFAULT now();
ALTER TABLE branches
    ADD COLUMN active     boolean NOT NULL DEFAULT true,
    ADD COLUMN updated_at timestamptz NOT NULL DEFAULT now();

-- An account is one person. It can be a member of several tenants.
CREATE TABLE accounts (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    email         text NOT NULL UNIQUE CHECK (email = lower(email)),
    name          text NOT NULL CHECK (btrim(name) <> ''),
    password_hash text NOT NULL,
    failed_logins int NOT NULL DEFAULT 0,
    locked_until  timestamptz,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE sessions (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id uuid NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    token_hash bytea NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL
);
CREATE INDEX ON sessions (account_id);

CREATE TABLE password_resets (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id uuid NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    token_hash bytea NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL
);
CREATE INDEX ON password_resets (account_id);

CREATE TABLE members (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id  uuid NOT NULL REFERENCES tenants (id),
    account_id uuid NOT NULL REFERENCES accounts (id),
    active     boolean NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, account_id),
    UNIQUE (tenant_id, id)
);
CREATE INDEX ON members (account_id);

-- Built-in roles compute their permissions, so they always include new modules:
-- owner and admin have all of them, viewer has every "*.read".
CREATE TABLE roles (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id   uuid NOT NULL REFERENCES tenants (id),
    name        text NOT NULL CHECK (btrim(name) <> ''),
    description text NOT NULL DEFAULT '',
    kind        text NOT NULL DEFAULT 'custom' CHECK (kind IN ('owner', 'admin', 'viewer', 'custom')),
    permissions text[] NOT NULL DEFAULT '{}' CHECK (kind = 'custom' OR permissions = '{}'),
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, name),
    UNIQUE (tenant_id, id)
);
CREATE UNIQUE INDEX one_builtin_role_per_tenant ON roles (tenant_id, kind) WHERE kind <> 'custom';

-- company_id NULL means the role applies to the whole tenant.
CREATE TABLE member_roles (
    tenant_id  uuid NOT NULL REFERENCES tenants (id),
    member_id  uuid NOT NULL,
    role_id    uuid NOT NULL,
    company_id uuid,
    UNIQUE NULLS NOT DISTINCT (tenant_id, member_id, role_id, company_id),
    FOREIGN KEY (tenant_id, member_id) REFERENCES members (tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, role_id) REFERENCES roles (tenant_id, id),
    FOREIGN KEY (tenant_id, company_id) REFERENCES companies (tenant_id, id)
);
CREATE INDEX ON member_roles (tenant_id, role_id);
CREATE INDEX ON member_roles (tenant_id, company_id);

CREATE TABLE invitations (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id  uuid NOT NULL REFERENCES tenants (id),
    email      text NOT NULL CHECK (email = lower(email)),
    role_id    uuid NOT NULL,
    company_id uuid,
    invited_by uuid NOT NULL,
    token_hash bytea NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    UNIQUE (tenant_id, email),
    FOREIGN KEY (tenant_id, role_id) REFERENCES roles (tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, company_id) REFERENCES companies (tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, invited_by) REFERENCES members (tenant_id, id) ON DELETE CASCADE
);

-- What the tenant has bought. The API can only read it.
CREATE TABLE tenant_plugins (
    tenant_id  uuid NOT NULL REFERENCES tenants (id),
    plugin     text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, plugin)
);

-- What each company has switched on.
CREATE TABLE company_plugins (
    tenant_id  uuid NOT NULL REFERENCES tenants (id),
    company_id uuid NOT NULL,
    plugin     text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, company_id, plugin),
    FOREIGN KEY (tenant_id, company_id) REFERENCES companies (tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, plugin) REFERENCES tenant_plugins (tenant_id, plugin) ON DELETE CASCADE
);

CREATE TABLE audit_log (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id  uuid NOT NULL REFERENCES tenants (id),
    member_id  uuid NOT NULL,
    company_id uuid,
    action     text NOT NULL,
    entity     text NOT NULL,
    entity_id  text NOT NULL,
    before     jsonb,
    after      jsonb,
    created_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, member_id) REFERENCES members (tenant_id, id)
);
CREATE INDEX ON audit_log (tenant_id, entity, entity_id);
CREATE INDEX ON audit_log (tenant_id, member_id);

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['roles','member_roles','invitations','tenant_plugins','company_plugins','audit_log'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format('CREATE POLICY tenant_isolation ON %I USING (tenant_id = current_setting(''app.tenant_id'')::uuid)', t);
    END LOOP;
END $$;
-- +goose StatementEnd

-- A transaction has one context at a time: a tenant, an account, or an email during login
-- (see db.Enter). nullif(..., '') is NULL when that context is not set, which matches nothing.
ALTER TABLE sessions ENABLE ROW LEVEL SECURITY;
ALTER TABLE sessions FORCE ROW LEVEL SECURITY;
CREATE POLICY own ON sessions USING (account_id = nullif(current_setting('app.account_id', true), '')::uuid);

ALTER TABLE password_resets ENABLE ROW LEVEL SECURITY;
ALTER TABLE password_resets FORCE ROW LEVEL SECURITY;
CREATE POLICY own ON password_resets USING (account_id = nullif(current_setting('app.account_id', true), '')::uuid);

ALTER TABLE members ENABLE ROW LEVEL SECURITY;
ALTER TABLE members FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON members USING (tenant_id = nullif(current_setting('app.tenant_id', true), '')::uuid);
CREATE POLICY own ON members FOR SELECT USING (account_id = nullif(current_setting('app.account_id', true), '')::uuid);

ALTER TABLE accounts ENABLE ROW LEVEL SECURITY;
ALTER TABLE accounts FORCE ROW LEVEL SECURITY;
CREATE POLICY own ON accounts USING (
    id = nullif(current_setting('app.account_id', true), '')::uuid
    OR email = nullif(current_setting('app.email', true), ''));
CREATE POLICY colleagues ON accounts FOR SELECT USING (EXISTS (
    SELECT 1 FROM members m
    WHERE m.account_id = accounts.id AND m.tenant_id = nullif(current_setting('app.tenant_id', true), '')::uuid));

DROP POLICY tenant_isolation ON tenants;
CREATE POLICY tenant_isolation ON tenants USING (id = nullif(current_setting('app.tenant_id', true), '')::uuid);
CREATE POLICY own ON tenants FOR SELECT USING (EXISTS (
    SELECT 1 FROM members m
    WHERE m.tenant_id = tenants.id AND m.account_id = nullif(current_setting('app.account_id', true), '')::uuid));
CREATE POLICY by_slug ON tenants FOR SELECT USING (slug = nullif(current_setting('app.tenant_slug', true), ''));

-- security_invoker keeps Row Level Security working through the view.
CREATE VIEW member_list WITH (security_invoker = true) AS
    SELECT m.id, m.tenant_id, m.account_id, a.email, a.name, m.active, m.created_at, m.updated_at
    FROM members m JOIN accounts a ON a.id = m.account_id;

GRANT UPDATE (name, updated_at) ON tenants TO erp_app;
GRANT SELECT, INSERT, UPDATE ON accounts TO erp_app;
GRANT SELECT, INSERT, DELETE ON sessions, password_resets, member_roles, invitations, company_plugins TO erp_app;
GRANT SELECT, INSERT, UPDATE ON members TO erp_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON roles TO erp_app;
GRANT SELECT ON tenant_plugins, member_list TO erp_app;
GRANT SELECT, INSERT ON audit_log TO erp_app;

-- +goose Down
DROP VIEW member_list;
DROP POLICY own ON tenants;
DROP POLICY by_slug ON tenants;
DROP TABLE audit_log, company_plugins, tenant_plugins, invitations, member_roles, roles CASCADE;
DROP TABLE accounts, members, sessions, password_resets CASCADE;
REVOKE UPDATE (name, updated_at) ON tenants FROM erp_app;
DROP POLICY tenant_isolation ON tenants;
CREATE POLICY tenant_isolation ON tenants USING (id = current_setting('app.tenant_id')::uuid);
ALTER TABLE branches DROP COLUMN active, DROP COLUMN updated_at;
ALTER TABLE companies DROP COLUMN active, DROP COLUMN updated_at;
ALTER TABLE tenants DROP COLUMN slug, DROP COLUMN active, DROP COLUMN updated_at;
