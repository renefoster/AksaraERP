-- +goose Up

CREATE TABLE employees (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id  uuid NOT NULL REFERENCES tenants (id),
    company_id uuid NOT NULL,
    branch_id  uuid NOT NULL,
    name       text NOT NULL CHECK (btrim(name) <> ''),
    position   text NOT NULL CHECK (btrim(position) <> ''),
    status     text NOT NULL DEFAULT 'active' CHECK (btrim(status) <> ''),
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, company_id, id),
    FOREIGN KEY (tenant_id, company_id) REFERENCES companies (tenant_id, id),
    FOREIGN KEY (tenant_id, company_id, branch_id) REFERENCES branches (tenant_id, company_id, id)
);
SELECT isolate_company('employees');

CREATE TABLE employee_private (
    tenant_id     uuid NOT NULL,
    company_id    uuid NOT NULL,
    employee_id   uuid NOT NULL,
    id_number     bytea, -- encrypted
    bank_account  bytea, -- encrypted
    PRIMARY KEY (tenant_id, company_id, employee_id),
    FOREIGN KEY (tenant_id, company_id, employee_id)
        REFERENCES employees (tenant_id, company_id, id) ON DELETE CASCADE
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
    CHECK (end_date IS NULL OR end_date >= start_date),
    FOREIGN KEY (tenant_id, company_id, employee_id)
        REFERENCES employees (tenant_id, company_id, id) ON DELETE CASCADE
);
CREATE INDEX ON employment_contracts (tenant_id, company_id, employee_id);
SELECT isolate_company('employment_contracts');

GRANT SELECT, INSERT, UPDATE, DELETE ON employees, employee_private, employment_contracts TO erp_app;

-- +goose Down
DROP TABLE employment_contracts, employee_private, employees;
