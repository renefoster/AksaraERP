-- +goose Up

-- The worker finds the companies that have a plugin switched on, to start their daily work.
-- The other rules stay as strict as they were: a query without a tenant is an error.
-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['companies', 'company_plugins'] LOOP
        EXECUTE format('DROP POLICY tenant_isolation ON %I', t);
        EXECUTE format('CREATE POLICY tenant_read ON %I FOR SELECT USING (CASE WHEN current_setting(''app.worker'', true) = ''on'' THEN true
            ELSE tenant_id = current_setting(''app.tenant_id'')::uuid END)', t);
        EXECUTE format('CREATE POLICY tenant_insert ON %I FOR INSERT WITH CHECK (tenant_id = current_setting(''app.tenant_id'')::uuid)', t);
        EXECUTE format('CREATE POLICY tenant_update ON %I FOR UPDATE USING (tenant_id = current_setting(''app.tenant_id'')::uuid)', t);
        EXECUTE format('CREATE POLICY tenant_delete ON %I FOR DELETE USING (tenant_id = current_setting(''app.tenant_id'')::uuid)', t);
    END LOOP;
END $$;
-- +goose StatementEnd

-- A row means that the daily events of that day are queued, so several servers do it once.
CREATE TABLE daily_runs (
    day        date PRIMARY KEY,
    created_at timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE daily_runs ENABLE ROW LEVEL SECURITY;
ALTER TABLE daily_runs FORCE ROW LEVEL SECURITY;
CREATE POLICY worker ON daily_runs USING (current_setting('app.worker', true) = 'on');

-- Becomes a journal draft on next_date. Counting from start_date keeps the 31st at month end.
CREATE TABLE recurring_journals (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id    uuid NOT NULL REFERENCES tenants (id),
    company_id   uuid NOT NULL,
    description  text NOT NULL CHECK (description <> ''),
    lines        jsonb NOT NULL,
    start_date   date NOT NULL,
    every_months int NOT NULL CHECK (every_months BETWEEN 1 AND 12),
    end_date     date,
    made         int NOT NULL DEFAULT 0, -- drafts made so far
    next_date    date NOT NULL GENERATED ALWAYS AS ((start_date + make_interval(months => made * every_months))::date) STORED,
    active       boolean NOT NULL DEFAULT true,
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, company_id) REFERENCES companies (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX ON recurring_journals (tenant_id, company_id);
SELECT isolate_company('recurring_journals');

-- Amounts are positive on the normal side of the account, as in the reports.
CREATE TABLE budgets (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id      uuid NOT NULL REFERENCES tenants (id),
    company_id     uuid NOT NULL,
    account_id     uuid NOT NULL,
    cost_center_id uuid,
    month          date NOT NULL CHECK (extract(day FROM month) = 1),
    amount         numeric(20, 2) NOT NULL,
    UNIQUE NULLS NOT DISTINCT (tenant_id, company_id, account_id, cost_center_id, month),
    FOREIGN KEY (tenant_id, company_id) REFERENCES companies (tenant_id, id),
    FOREIGN KEY (tenant_id, company_id, account_id) REFERENCES ledger_accounts (tenant_id, company_id, id),
    FOREIGN KEY (tenant_id, company_id, cost_center_id) REFERENCES cost_centers (tenant_id, company_id, id)
);
CREATE INDEX ON budgets (tenant_id, company_id, month);
CREATE INDEX ON budgets (tenant_id, company_id, cost_center_id);
SELECT isolate_company('budgets');

GRANT SELECT, INSERT ON daily_runs TO erp_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON recurring_journals, budgets TO erp_app;

-- +goose Down
DROP TABLE budgets, recurring_journals, daily_runs;
-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['companies', 'company_plugins'] LOOP
        EXECUTE format('DROP POLICY tenant_read ON %I', t);
        EXECUTE format('DROP POLICY tenant_insert ON %I', t);
        EXECUTE format('DROP POLICY tenant_update ON %I', t);
        EXECUTE format('DROP POLICY tenant_delete ON %I', t);
        EXECUTE format('CREATE POLICY tenant_isolation ON %I USING (tenant_id = current_setting(''app.tenant_id'')::uuid)', t);
    END LOOP;
END $$;
-- +goose StatementEnd
