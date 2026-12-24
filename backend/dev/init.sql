-- Runs once, when the local database volume is created.
-- erp_owner owns the tables and runs migrations. erp_app is what the API uses.
-- Neither is a superuser, so Row Level Security applies to both.
CREATE ROLE erp_owner LOGIN PASSWORD 'dev';
CREATE ROLE erp_app LOGIN PASSWORD 'dev';
CREATE DATABASE erp OWNER erp_owner;
CREATE DATABASE erp_test OWNER erp_owner;
-- erp_backup only reads, for pg_dump. Forced Row Level Security would hide every row from
-- the other roles, so it bypasses the policies. See docs/BACKUP.md.
CREATE ROLE erp_backup LOGIN PASSWORD 'dev' BYPASSRLS IN ROLE pg_read_all_data;
