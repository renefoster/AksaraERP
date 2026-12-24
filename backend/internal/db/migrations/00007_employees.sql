-- +goose Up

CREATE TABLE employees (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id  uuid NOT NULL REFERENCES tenants (id),
    company_id uuid NOT NULL,
    branch_id  uuid NOT NULL,
    name       text NOT NULL CHECK (btrim(name) <> ''),
    position   text NOT NULL CHECK (btrim(position) <> ''),
    status     text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'inactive')),
    member_id  uuid, -- the person's login in this tenant
    manager_id uuid CHECK (manager_id <> id), -- the direct manager
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, company_id, id),
    UNIQUE (tenant_id, member_id, company_id),
    FOREIGN KEY (tenant_id, member_id) REFERENCES members (tenant_id, id),
    FOREIGN KEY (tenant_id, company_id, manager_id) REFERENCES employees (tenant_id, company_id, id),
    FOREIGN KEY (tenant_id, company_id) REFERENCES companies (tenant_id, id),
    FOREIGN KEY (tenant_id, company_id, branch_id) REFERENCES branches (tenant_id, company_id, id)
);
CREATE INDEX ON employees (tenant_id, manager_id);
SELECT isolate_company('employees');
-- For the own and team lists, see db.OpenCompanies. The query itself picks the rows.
CREATE POLICY all_companies ON employees FOR SELECT USING (
    tenant_id = nullif(current_setting('app.tenant_id', true), '')::uuid
    AND current_setting('app.all_companies', true) = 'on');

-- No cascade from employees: deleting an employee must not destroy private data or contracts.
CREATE TABLE employee_private (
    id           uuid NOT NULL, -- the employee's id
    tenant_id    uuid NOT NULL,
    company_id   uuid NOT NULL,
    id_number    bytea, -- encrypted
    bank_account bytea, -- encrypted
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, company_id, id),
    FOREIGN KEY (tenant_id, company_id, id) REFERENCES employees (tenant_id, company_id, id)
);
SELECT isolate_company('employee_private');

CREATE TABLE employment_contracts (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id     uuid NOT NULL,
    company_id    uuid NOT NULL,
    employee_id   uuid NOT NULL,
    start_date    date NOT NULL,
    end_date      date,
    contract_type text NOT NULL CHECK (btrim(contract_type) <> ''),
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    CHECK (end_date IS NULL OR end_date >= start_date),
    FOREIGN KEY (tenant_id, company_id, employee_id) REFERENCES employees (tenant_id, company_id, id)
);
CREATE INDEX ON employment_contracts (tenant_id, company_id, employee_id);
SELECT isolate_company('employment_contracts');

GRANT SELECT, INSERT, UPDATE, DELETE ON employees, employee_private, employment_contracts TO erp_app;

-- +goose Down
DROP TABLE employment_contracts, employee_private, employees;
