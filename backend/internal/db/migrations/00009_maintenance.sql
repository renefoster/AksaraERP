-- +goose Up

-- erp reencrypt runs as the table owner and must reach the encrypted values of every
-- tenant and account. The policy names the owner role, so the API role gains nothing by
-- setting app.maintenance itself. Every table in db.Encrypted needs it.
CREATE POLICY maintenance ON account_mfa TO erp_owner USING (current_setting('app.maintenance', true) = 'on');
CREATE POLICY maintenance ON idempotency_keys TO erp_owner USING (current_setting('app.maintenance', true) = 'on');
CREATE POLICY maintenance ON employee_private TO erp_owner USING (current_setting('app.maintenance', true) = 'on');

-- +goose Down
DROP POLICY maintenance ON employee_private;
DROP POLICY maintenance ON idempotency_keys;
DROP POLICY maintenance ON account_mfa;
