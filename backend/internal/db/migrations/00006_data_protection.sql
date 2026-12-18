-- +goose Up

-- Not columns of accounts: colleagues may read that table.
CREATE TABLE account_mfa (
    account_id uuid PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
    secret     bytea NOT NULL, -- encrypted
    confirmed  boolean NOT NULL DEFAULT false,
    last_step  bigint NOT NULL DEFAULT 0, -- the time step of the last accepted code
    created_at timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE account_mfa ENABLE ROW LEVEL SECURITY;
ALTER TABLE account_mfa FORCE ROW LEVEL SECURITY;
CREATE POLICY own ON account_mfa USING (account_id = nullif(current_setting('app.account_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON account_mfa TO erp_app;

ALTER TABLE sessions ADD COLUMN mfa boolean NOT NULL DEFAULT false;
GRANT UPDATE (mfa) ON sessions TO erp_app;

-- Saved answers are encrypted from now on. The old ones are readable, so they go.
TRUNCATE idempotency_keys;
ALTER TABLE idempotency_keys DROP COLUMN response, ADD COLUMN response bytea;

-- +goose Down
TRUNCATE idempotency_keys;
ALTER TABLE idempotency_keys DROP COLUMN response, ADD COLUMN response json;
REVOKE UPDATE (mfa) ON sessions FROM erp_app;
ALTER TABLE sessions DROP COLUMN mfa;
DROP TABLE account_mfa;
