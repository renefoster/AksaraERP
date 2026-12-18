-- +goose Up

-- Every new table calls one of these two. Use isolate_company for ledgers and personal
-- data: rows then stay invisible until the request has been allowed into that company.
-- +goose StatementBegin
CREATE FUNCTION isolate_tenant(t regclass) RETURNS void LANGUAGE plpgsql AS $$
BEGIN
    EXECUTE format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %s FORCE ROW LEVEL SECURITY', t);
    EXECUTE format('CREATE POLICY tenant_isolation ON %s USING (
        tenant_id = nullif(current_setting(''app.tenant_id'', true), '''')::uuid)', t);
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE FUNCTION isolate_company(t regclass) RETURNS void LANGUAGE plpgsql AS $$
BEGIN
    EXECUTE format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %s FORCE ROW LEVEL SECURITY', t);
    EXECUTE format('CREATE POLICY company_isolation ON %s USING (
        tenant_id = nullif(current_setting(''app.tenant_id'', true), '''')::uuid
        AND company_id = nullif(current_setting(''app.company_id'', true), '''')::uuid)', t);
END $$;
-- +goose StatementEnd

-- Not every change is made by a member: the worker and, later, website customers act too.
ALTER TABLE audit_log
    ALTER COLUMN member_id DROP NOT NULL,
    ADD COLUMN actor text NOT NULL DEFAULT 'member' CHECK (actor IN ('member', 'customer', 'system')),
    ADD CHECK ((actor = 'member') = (member_id IS NOT NULL));

-- The answer to a request that carried an Idempotency-Key, saved in the same transaction.
CREATE TABLE idempotency_keys (
    tenant_id    uuid NOT NULL REFERENCES tenants (id),
    member_id    uuid NOT NULL,
    key          text NOT NULL,
    request_hash bytea NOT NULL,
    response     json, -- json, not jsonb: the answer must come back unchanged
    created_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, member_id, key),
    FOREIGN KEY (tenant_id, member_id) REFERENCES members (tenant_id, id)
);
CREATE INDEX ON idempotency_keys (created_at);
SELECT isolate_tenant('idempotency_keys');

-- One row per event and listener, deleted once the listener has succeeded.
CREATE TABLE event_queue (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id  uuid NOT NULL REFERENCES tenants (id),
    company_id uuid NOT NULL,
    event      text NOT NULL,
    plugin     text NOT NULL, -- the listener; empty for the core
    payload    json NOT NULL,
    attempts   int NOT NULL DEFAULT 0,
    run_at     timestamptz NOT NULL DEFAULT now(),
    last_error text,
    created_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, company_id) REFERENCES companies (tenant_id, id)
);
CREATE INDEX ON event_queue (run_at);
CREATE INDEX ON event_queue (tenant_id, company_id);
SELECT isolate_tenant('event_queue');

-- The worker finds due events and old keys of all tenants, and nothing else.
CREATE POLICY worker ON event_queue USING (current_setting('app.worker', true) = 'on');
CREATE POLICY worker ON idempotency_keys USING (current_setting('app.worker', true) = 'on');

-- Which company's website answers on a domain. The API can only read it.
CREATE TABLE site_domains (
    domain     text PRIMARY KEY CHECK (domain = lower(domain) AND domain <> ''),
    tenant_id  uuid NOT NULL REFERENCES tenants (id),
    company_id uuid NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, company_id) REFERENCES companies (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX ON site_domains (tenant_id, company_id);
SELECT isolate_tenant('site_domains');
CREATE POLICY by_domain ON site_domains FOR SELECT USING (domain = nullif(current_setting('app.domain', true), ''));

GRANT SELECT, INSERT, UPDATE, DELETE ON idempotency_keys, event_queue TO erp_app;
GRANT SELECT ON site_domains TO erp_app;

-- +goose Down
DROP TABLE site_domains, event_queue, idempotency_keys;
-- Fails when other actors have written entries; the audit log is never thrown away.
ALTER TABLE audit_log ALTER COLUMN member_id SET NOT NULL, DROP COLUMN actor;
DROP FUNCTION isolate_tenant(regclass), isolate_company(regclass);
