-- +goose Up

-- Findings of the isolation audit (docs/RLS-AUDIT.md).

-- 1. Colleagues may read accounts, so the password hash and the lockout state leave that
--    table, like the two-factor secret did in 00006.
CREATE TABLE account_passwords (
    account_id    uuid PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
    password_hash text NOT NULL,
    failed_logins int NOT NULL DEFAULT 0,
    locked_until  timestamptz
);
ALTER TABLE accounts NO FORCE ROW LEVEL SECURITY;
INSERT INTO account_passwords (account_id, password_hash, failed_logins, locked_until)
    SELECT id, password_hash, failed_logins, locked_until FROM accounts;
ALTER TABLE accounts FORCE ROW LEVEL SECURITY;
ALTER TABLE accounts DROP COLUMN password_hash, DROP COLUMN failed_logins, DROP COLUMN locked_until;

ALTER TABLE account_passwords ENABLE ROW LEVEL SECURITY;
ALTER TABLE account_passwords FORCE ROW LEVEL SECURITY;
CREATE POLICY own ON account_passwords USING (account_id = nullif(current_setting('app.account_id', true), '')::uuid);
-- An account is created during an invitation or by an operator, in the context of its email.
CREATE POLICY new_account ON account_passwords FOR INSERT WITH CHECK (EXISTS (
    SELECT 1 FROM accounts a
    WHERE a.id = account_passwords.account_id AND a.email = nullif(current_setting('app.email', true), '')));
GRANT SELECT, INSERT, UPDATE ON account_passwords TO erp_app;

-- 2. The API changes only these columns. Narrower grants keep a faulty query from moving
--    a membership to another account or rewriting an email address.
REVOKE UPDATE ON accounts, members FROM erp_app;
GRANT UPDATE (name, updated_at) ON accounts TO erp_app;
GRANT UPDATE (active, updated_at) ON members TO erp_app;

-- +goose Down
REVOKE UPDATE (active, updated_at) ON members FROM erp_app;
REVOKE UPDATE (name, updated_at) ON accounts FROM erp_app;
GRANT UPDATE ON accounts, members TO erp_app;
ALTER TABLE accounts
    ADD COLUMN password_hash text,
    ADD COLUMN failed_logins int NOT NULL DEFAULT 0,
    ADD COLUMN locked_until  timestamptz;
ALTER TABLE accounts NO FORCE ROW LEVEL SECURITY;
ALTER TABLE account_passwords NO FORCE ROW LEVEL SECURITY;
UPDATE accounts a SET password_hash = p.password_hash, failed_logins = p.failed_logins, locked_until = p.locked_until
    FROM account_passwords p WHERE p.account_id = a.id;
ALTER TABLE accounts FORCE ROW LEVEL SECURITY;
ALTER TABLE accounts ALTER COLUMN password_hash SET NOT NULL;
DROP TABLE account_passwords;
