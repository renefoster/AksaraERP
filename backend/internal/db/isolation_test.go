package db_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"erp/internal/db"
)

// scope says who may see a table's rows.
type scope int

const (
	tenantWide  scope = iota // every request inside the tenant
	companyWide              // only after db.EnterCompany for that company
	ownAccount               // only the account itself
	workerOnly               // only the worker
)

// fixture is one table in the isolation matrix. SQL uses :tenant, :company, :account,
// :member, :role and :journal for the ids of the seeded rows of tenant A.
type fixture struct {
	scope scope
	// seed adds a row of tenant A, company A1 or account 1. Empty when another fixture
	// or a trigger already adds one.
	seed string
	// mine selects the seeded rows.
	mine string
	// insert tries to add a row for tenant A, company A1 or account 1 from outside.
	// Empty when the API role cannot insert at all.
	insert string
	// colleagues: other companies of the tenant may see it, although it is per account.
	colleagues bool
	// worker: the worker may see it.
	worker bool
	// allCompanies: db.OpenCompanies lets the tenant's other companies read it.
	allCompanies bool
}

// Every table must be listed here; TestIsolationCoversEveryTable fails otherwise.
var fixtures = map[string]fixture{
	"tenants": {scope: tenantWide, mine: `id = :tenant`},
	"companies": {scope: tenantWide, mine: `id = :company`, worker: true,
		insert: `INSERT INTO companies (tenant_id, code, name) VALUES (:tenant, 'X' || gen_random_uuid(), 'X')`},
	"branches": {scope: tenantWide, mine: `tenant_id = :tenant`,
		seed:   `INSERT INTO branches (tenant_id, company_id, code, name) VALUES (:tenant, :company, 'B' || gen_random_uuid(), 'B')`,
		insert: `INSERT INTO branches (tenant_id, company_id, code, name) VALUES (:tenant, :company, 'B' || gen_random_uuid(), 'B')`},
	"accounts": {scope: ownAccount, mine: `id = :account`, colleagues: true,
		insert: `INSERT INTO accounts (email, name) VALUES (gen_random_uuid() || '@example.com', 'X')`},
	"account_passwords": {scope: ownAccount, mine: `account_id = :account`,
		seed:   `INSERT INTO account_passwords (account_id, password_hash) VALUES (:account, '-')`,
		insert: `INSERT INTO account_passwords (account_id, password_hash) VALUES (:account, '-')`},
	"account_mfa": {scope: ownAccount, mine: `account_id = :account`,
		seed:   `INSERT INTO account_mfa (account_id, secret) VALUES (:account, '\x00')`,
		insert: `INSERT INTO account_mfa (account_id, secret) VALUES (:account, '\x00')`},
	"sessions": {scope: ownAccount, mine: `account_id = :account`,
		seed:   `INSERT INTO sessions (account_id, token_hash, expires_at) VALUES (:account, gen_random_uuid()::text::bytea, now() + interval '1 day')`,
		insert: `INSERT INTO sessions (account_id, token_hash, expires_at) VALUES (:account, gen_random_uuid()::text::bytea, now() + interval '1 day')`},
	"password_resets": {scope: ownAccount, mine: `account_id = :account`,
		seed:   `INSERT INTO password_resets (account_id, token_hash, expires_at) VALUES (:account, gen_random_uuid()::text::bytea, now() + interval '1 hour')`,
		insert: `INSERT INTO password_resets (account_id, token_hash, expires_at) VALUES (:account, gen_random_uuid()::text::bytea, now() + interval '1 hour')`},
	"members": {scope: tenantWide, mine: `tenant_id = :tenant`,
		insert: `INSERT INTO members (tenant_id, account_id) VALUES (:tenant, :account)`},
	"roles": {scope: tenantWide, mine: `tenant_id = :tenant`,
		insert: `INSERT INTO roles (tenant_id, name) VALUES (:tenant, 'R' || gen_random_uuid())`},
	"member_roles": {scope: tenantWide, mine: `tenant_id = :tenant`,
		seed:   `INSERT INTO member_roles (tenant_id, member_id, role_id, company_id) VALUES (:tenant, :member, :role, :company)`,
		insert: `INSERT INTO member_roles (tenant_id, member_id, role_id) VALUES (:tenant, :member, :role)`},
	"invitations": {scope: tenantWide, mine: `tenant_id = :tenant`,
		seed: `INSERT INTO invitations (tenant_id, email, role_id, company_id, invited_by, token_hash, expires_at)
			VALUES (:tenant, gen_random_uuid() || '@example.com', :role, :company, :member, gen_random_uuid()::text::bytea, now() + interval '1 day')`,
		insert: `INSERT INTO invitations (tenant_id, email, role_id, invited_by, token_hash, expires_at)
			VALUES (:tenant, gen_random_uuid() || '@example.com', :role, :member, gen_random_uuid()::text::bytea, now() + interval '1 day')`},
	"tenant_plugins": {scope: tenantWide, mine: `tenant_id = :tenant`,
		seed: `INSERT INTO tenant_plugins (tenant_id, plugin) VALUES (:tenant, 'isolation')`},
	"company_plugins": {scope: tenantWide, mine: `tenant_id = :tenant`, worker: true,
		seed:   `INSERT INTO company_plugins (tenant_id, company_id, plugin) VALUES (:tenant, :company, 'isolation')`,
		insert: `INSERT INTO company_plugins (tenant_id, company_id, plugin) VALUES (:tenant, :company, 'isolation')`},
	"audit_log": {scope: tenantWide, mine: `tenant_id = :tenant`,
		seed:   `INSERT INTO audit_log (tenant_id, member_id, company_id, action, entity, entity_id) VALUES (:tenant, :member, :company, 'test', 'test', '1')`,
		insert: `INSERT INTO audit_log (tenant_id, member_id, action, entity, entity_id) VALUES (:tenant, :member, 'test', 'test', '1')`},
	"idempotency_keys": {scope: tenantWide, mine: `tenant_id = :tenant`, worker: true,
		seed:   `INSERT INTO idempotency_keys (tenant_id, member_id, key, request_hash) VALUES (:tenant, :member, gen_random_uuid(), '\x00')`,
		insert: `INSERT INTO idempotency_keys (tenant_id, member_id, key, request_hash) VALUES (:tenant, :member, gen_random_uuid(), '\x00')`},
	"event_queue": {scope: tenantWide, mine: `tenant_id = :tenant`, worker: true,
		seed:   `INSERT INTO event_queue (tenant_id, company_id, event, plugin, payload) VALUES (:tenant, :company, 'test', '', '{}')`,
		insert: `INSERT INTO event_queue (tenant_id, company_id, event, plugin, payload) VALUES (:tenant, :company, 'test', '', '{}')`},
	"site_domains": {scope: tenantWide, mine: `tenant_id = :tenant`,
		seed: `INSERT INTO site_domains (domain, tenant_id, company_id) VALUES (gen_random_uuid() || '.example.com', :tenant, :company)`},
	"daily_runs": {scope: workerOnly, mine: `true`, worker: true,
		seed:   `INSERT INTO daily_runs (day) VALUES ('2999-12-31') ON CONFLICT DO NOTHING`,
		insert: `INSERT INTO daily_runs (day) VALUES ('2999-12-30')`},
	"ledger_settings": {scope: companyWide, mine: `company_id = :company`,
		insert: `INSERT INTO ledger_settings (tenant_id, company_id) VALUES (:tenant, :company)`},
	"ledger_accounts": {scope: companyWide, mine: `company_id = :company`,
		insert: `INSERT INTO ledger_accounts (tenant_id, company_id, code, name, category) VALUES (:tenant, :company, gen_random_uuid(), 'X', 'equity')`},
	"cost_centers": {scope: companyWide, mine: `company_id = :company`,
		seed:   `INSERT INTO cost_centers (tenant_id, company_id, code, name) VALUES (:tenant, :company, gen_random_uuid(), 'X')`,
		insert: `INSERT INTO cost_centers (tenant_id, company_id, code, name) VALUES (:tenant, :company, gen_random_uuid(), 'X')`},
	"journal_drafts": {scope: companyWide, mine: `company_id = :company`,
		seed:   `INSERT INTO journal_drafts (tenant_id, company_id, date, description, lines) VALUES (:tenant, :company, current_date, 'X', '[]')`,
		insert: `INSERT INTO journal_drafts (tenant_id, company_id, date, description, lines) VALUES (:tenant, :company, current_date, 'X', '[]')`},
	"number_series": {scope: companyWide, mine: `company_id = :company`,
		seed:   `INSERT INTO number_series (tenant_id, company_id, series, last) VALUES (:tenant, :company, gen_random_uuid(), 0)`,
		insert: `INSERT INTO number_series (tenant_id, company_id, series, last) VALUES (:tenant, :company, gen_random_uuid(), 0)`},
	"journals": {scope: companyWide, mine: `company_id = :company`,
		insert: `INSERT INTO journals (tenant_id, company_id, number, date, description, source, total)
			VALUES (:tenant, :company, gen_random_uuid(), current_date, 'X', 'test', 1)`},
	"journal_lines": {scope: companyWide, mine: `company_id = :company`,
		insert: `INSERT INTO journal_lines (tenant_id, company_id, journal_id, account_id, debit, credit)
			SELECT :tenant, :company, :journal, :journal, 1, 0`},
	"recurring_journals": {scope: companyWide, mine: `company_id = :company`,
		seed: `INSERT INTO recurring_journals (tenant_id, company_id, description, lines, start_date, every_months)
			VALUES (:tenant, :company, 'X', '[]', current_date, 1)`,
		insert: `INSERT INTO recurring_journals (tenant_id, company_id, description, lines, start_date, every_months)
			VALUES (:tenant, :company, 'X', '[]', current_date, 1)`},
	"employees": {scope: companyWide, mine: `company_id = :company`, allCompanies: true,
		seed: `INSERT INTO employees (tenant_id, company_id, branch_id, name, position)
			SELECT :tenant, :company, id, 'E', 'P' FROM branches WHERE company_id = :company LIMIT 1`,
		insert: `INSERT INTO employees (tenant_id, company_id, branch_id, name, position)
			VALUES (:tenant, :company, gen_random_uuid(), 'E', 'P')`},
	"employee_private": {scope: companyWide, mine: `company_id = :company`,
		seed: `INSERT INTO employee_private (id, tenant_id, company_id)
			SELECT id, tenant_id, company_id FROM employees WHERE company_id = :company LIMIT 1`,
		insert: `INSERT INTO employee_private (id, tenant_id, company_id) VALUES (gen_random_uuid(), :tenant, :company)`},
	"employment_contracts": {scope: companyWide, mine: `company_id = :company`,
		seed: `INSERT INTO employment_contracts (tenant_id, company_id, employee_id, kind, start_date)
			SELECT tenant_id, company_id, id, 'permanent', current_date FROM employees WHERE company_id = :company LIMIT 1`,
		insert: `INSERT INTO employment_contracts (tenant_id, company_id, employee_id, kind, start_date)
			VALUES (:tenant, :company, gen_random_uuid(), 'permanent', current_date)`},
	"budgets": {scope: companyWide, mine: `company_id = :company`,
		seed: `INSERT INTO budgets (tenant_id, company_id, account_id, month, amount)
			SELECT :tenant, :company, id, date_trunc('month', current_date), 1 FROM ledger_accounts WHERE code = '6101'`,
		insert: `INSERT INTO budgets (tenant_id, company_id, account_id, month, amount)
			VALUES (:tenant, :company, gen_random_uuid(), '2999-01-01', 1)`},
}

// seeded holds the ids of tenant A's rows.
type seeded struct {
	account            string // account 1, a member of tenant A
	company2, account2 string // a second company of tenant A; an account that is only in tenant B
	vars               *strings.Replacer
}

var seedOnce = sync.OnceValues(seedIsolation)

func seedIsolation() (*seeded, error) {
	ctx := context.Background()
	s := &seeded{}
	ids := map[string]string{"tenant": tenantA, "company": tenantA}
	sub := func(sql string) string {
		var pairs []string
		for k, v := range ids {
			pairs = append(pairs, ":"+k, "'"+v+"'::uuid")
		}
		return strings.NewReplacer(pairs...).Replace(sql)
	}
	exec := func(to db.Context, value, company, sql string, scan ...any) error {
		return db.With(ctx, owner, to, value, func(tx pgx.Tx) error {
			if company != "" {
				if err := db.EnterCompany(ctx, tx, company); err != nil {
					return err
				}
			}
			if len(scan) > 0 {
				return tx.QueryRow(ctx, sub(sql)).Scan(scan...)
			}
			_, err := tx.Exec(ctx, sub(sql))
			return err
		})
	}
	var account, account2, member, role, journal string
	steps := []error{
		exec(db.Tenant, tenantA, "", `INSERT INTO companies (tenant_id, code, name) VALUES (:tenant, 'A2', 'A2') RETURNING id::text`, &s.company2),
		exec(db.Email, "iso-1@example.com", "", `INSERT INTO accounts (email, name) VALUES ('iso-1@example.com', 'One') RETURNING id::text`, &account),
		exec(db.Email, "iso-2@example.com", "", `INSERT INTO accounts (email, name) VALUES ('iso-2@example.com', 'Two') RETURNING id::text`, &account2),
	}
	if err := errors.Join(steps...); err != nil {
		return nil, err
	}
	ids["account"] = account
	steps = []error{
		exec(db.Tenant, tenantA, "", `INSERT INTO members (tenant_id, account_id) VALUES (:tenant, :account) RETURNING id::text`, &member),
		exec(db.Tenant, tenantB, "", `INSERT INTO members (tenant_id, account_id) VALUES ('`+tenantB+`', '`+account2+`')`),
		exec(db.Tenant, tenantA, "", `INSERT INTO roles (tenant_id, name) VALUES (:tenant, 'Isolation') RETURNING id::text`, &role),
		exec(db.Tenant, tenantA, tenantA, `
			WITH j AS (
				INSERT INTO journals (tenant_id, company_id, number, date, description, source, total)
				VALUES (:tenant, :company, 'ISO-1', current_date, 'X', 'test', 1) RETURNING id, tenant_id, company_id)
			INSERT INTO journal_lines (tenant_id, company_id, journal_id, account_id, debit, credit)
			SELECT j.tenant_id, j.company_id, j.id, a.id, v.d, v.c
			FROM j, (VALUES ('1111', 1, 0), ('4101', 0, 1)) v (code, d, c) JOIN ledger_accounts a ON a.code = v.code
			RETURNING journal_id::text`, &journal),
	}
	if err := errors.Join(steps...); err != nil {
		return nil, err
	}
	ids["member"], ids["role"], ids["journal"] = member, role, journal
	// Rows that others refer to come first.
	first := []string{"tenant_plugins", "branches", "employees"}
	names := slices.Clone(first)
	for name := range fixtures {
		if !slices.Contains(first, name) {
			names = append(names, name)
		}
	}
	for _, name := range names {
		f := fixtures[name]
		if f.seed == "" {
			continue
		}
		var err error
		switch f.scope {
		case ownAccount:
			err = exec(db.Account, account, "", f.seed)
		case workerOnly:
			err = exec(db.Worker, "on", "", f.seed)
		default:
			err = exec(db.Tenant, tenantA, tenantA, f.seed)
		}
		if err != nil {
			return nil, fmt.Errorf("seed %s: %w", name, err)
		}
	}
	s.account, s.account2 = account, account2
	var pairs []string
	for k, v := range ids {
		pairs = append(pairs, ":"+k, "'"+v+"'::uuid")
	}
	s.vars = strings.NewReplacer(pairs...)
	return s, nil
}

// view is one database context a request can be in.
type view struct {
	name    string
	to      db.Context
	value   string
	company string
	open    bool // db.OpenCompanies
}

// inView runs fn as the API role in v and always rolls back.
func inView(ctx context.Context, v view, fn func(pgx.Tx) error) error {
	tx, err := app.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := db.Enter(ctx, tx, v.to, v.value); err != nil {
		return err
	}
	if v.company != "" {
		if err := db.EnterCompany(ctx, tx, v.company); err != nil {
			return err
		}
	}
	if v.open {
		if err := db.OpenCompanies(ctx, tx); err != nil {
			return err
		}
	}
	return fn(tx)
}

// refused reports whether err is how a policy refuses: no rows, or an error because the
// context it needs is missing.
func refused(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "42501" || pgErr.Code == "22P02")
}

func TestIsolationCoversEveryTable(t *testing.T) {
	rows, err := owner.Query(t.Context(), `
		SELECT relname FROM pg_class WHERE relnamespace = 'public'::regnamespace AND relkind IN ('r', 'p')
		  AND relname <> 'goose_db_version' ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		if _, ok := fixtures[table]; !ok {
			t.Errorf("table %s has no fixture in isolation_test.go: add one, with a seeded row and an insert from outside", table)
		}
	}
	for table := range fixtures {
		if !slices.Contains(tables, table) {
			t.Errorf("fixture for %s, which does not exist", table)
		}
	}
}

// Seeds a row of tenant A, company A1 or account 1 in every table, then looks at it from
// every other context: it must stay invisible, and no write may reach it.
func TestRowsStayInTheirTenantCompanyAndAccount(t *testing.T) {
	ctx := t.Context()
	s, err := seedOnce()
	if err != nil {
		t.Fatal(err)
	}
	own := map[scope]view{
		tenantWide:  {"tenant A", db.Tenant, tenantA, tenantA, false},
		companyWide: {"tenant A, company A1", db.Tenant, tenantA, tenantA, false},
		ownAccount:  {"account 1", db.Account, s.account, "", false},
		workerOnly:  {"worker", db.Worker, "on", "", false},
	}
	others := []view{
		{"tenant B", db.Tenant, tenantB, tenantB, false},
		{"tenant A, company A2", db.Tenant, tenantA, s.company2, false},
		{"tenant A, no company", db.Tenant, tenantA, "", false},
		{"tenant A, all companies opened", db.Tenant, tenantA, s.company2, true},
		{"tenant B, all companies opened", db.Tenant, tenantB, tenantB, true},
		{"account 2", db.Account, s.account2, "", false},
		{"email of account 2", db.Email, "iso-2@example.com", "", false},
		{"another domain", db.Domain, "nobody.example.com", "", false},
		{"website of tenant A", db.Site, tenantA, tenantA, false},
		{"website of tenant B", db.Site, tenantB, tenantB, false},
		{"worker", db.Worker, "on", "", false},
		{"maintenance, as the API role", db.Maintenance, "on", "", false},
		{"no context", db.Tenant, "", "", false},
	}
	// May v see the seeded rows of f?
	allowed := func(f fixture, v view) bool {
		switch {
		case v.name == "worker":
			return f.worker
		case v.open && v.value == tenantA && f.allCompanies:
			return true
		case v.to == db.Tenant && v.value == tenantA:
			return f.scope == tenantWide || f.colleagues
		}
		return false
	}

	for table, f := range fixtures {
		t.Run(table, func(t *testing.T) {
			mine := s.vars.Replace(f.mine)
			count := func(v view) (int, error) {
				var n int
				err := inView(ctx, v, func(tx pgx.Tx) error {
					return tx.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE `+mine).Scan(&n)
				})
				return n, err
			}
			if n, err := count(own[f.scope]); err != nil || n == 0 {
				t.Fatalf("%s does not see its own rows: %d (%v)", own[f.scope].name, n, err)
			}
			col, canUpdate, canDelete := writable(t, table)
			for _, v := range others {
				if allowed(f, v) {
					continue
				}
				if n, err := count(v); n != 0 || (err != nil && !refused(err)) {
					t.Errorf("%s sees %d rows (%v)", v.name, n, err)
				}
				if canUpdate {
					checkNoRows(t, v, `UPDATE `+table+` SET `+col+` = `+col+` WHERE `+mine)
				}
				if canDelete {
					checkNoRows(t, v, `DELETE FROM `+table+` WHERE `+mine)
				}
				if f.insert != "" {
					err := inView(ctx, v, func(tx pgx.Tx) error {
						_, err := tx.Exec(ctx, s.vars.Replace(f.insert))
						return err
					})
					if err == nil {
						t.Errorf("%s added a row", v.name)
					} else if table != "journals" && !refused(err) {
						// journals: the period check finds no settings before the policy runs.
						t.Errorf("%s: want a row level security error, got %v", v.name, err)
					}
				}
			}
		})
	}
}

// writable returns a column the API role may update, and whether it may delete.
func writable(t *testing.T, table string) (col string, update, del bool) {
	t.Helper()
	err := owner.QueryRow(t.Context(), `
		SELECT coalesce((
			SELECT p.column_name FROM information_schema.column_privileges p
			JOIN information_schema.columns c USING (table_schema, table_name, column_name)
			WHERE p.table_schema = 'public' AND p.table_name = $1 AND p.grantee = 'erp_app' AND p.privilege_type = 'UPDATE'
			  AND c.is_generated = 'NEVER' AND c.is_identity = 'NO'
			ORDER BY p.column_name = 'updated_at' DESC, p.column_name LIMIT 1), ''),
			has_table_privilege('erp_app', $1, 'DELETE')`, table).Scan(&col, &del)
	if err != nil {
		t.Fatal(err)
	}
	return col, col != "", del
}

func checkNoRows(t *testing.T, v view, sql string) {
	t.Helper()
	var n int64
	err := inView(t.Context(), v, func(tx pgx.Tx) error {
		tag, err := tx.Exec(t.Context(), sql)
		n = tag.RowsAffected()
		return err
	})
	if n != 0 || (err != nil && !refused(err)) {
		t.Errorf("%s: %q changed %d rows (%v)", v.name, sql, n, err)
	}
}

// The API role must have no way around the policies, even with arbitrary SQL. It can still
// choose its own context (see docs/RLS-AUDIT.md), so the policies guard against mistakes in
// queries, not against code that sets another tenant on purpose.
func TestAPIRoleCannotBypassIsolation(t *testing.T) {
	ctx := t.Context()
	var problems []string
	err := owner.QueryRow(ctx, `
		SELECT array_remove(ARRAY[
			CASE WHEN r.rolsuper THEN 'superuser' END,
			CASE WHEN r.rolbypassrls THEN 'bypassrls' END,
			CASE WHEN r.rolcreaterole THEN 'createrole' END,
			CASE WHEN r.rolcreatedb THEN 'createdb' END,
			CASE WHEN EXISTS (SELECT 1 FROM pg_auth_members WHERE member = r.oid) THEN 'member of another role' END,
			CASE WHEN EXISTS (SELECT 1 FROM pg_class WHERE relowner = r.oid) THEN 'owns a table' END,
			CASE WHEN EXISTS (SELECT 1 FROM pg_proc WHERE proowner = r.oid) THEN 'owns a function' END,
			CASE WHEN has_schema_privilege(r.oid, 'public', 'CREATE') THEN 'may create in public' END,
			CASE WHEN has_database_privilege(r.oid, current_database(), 'CREATE') THEN 'may create schemas' END
		], NULL) FROM pg_roles r WHERE r.rolname = 'erp_app'`).Scan(&problems)
	if err != nil {
		t.Fatal(err)
	}
	// TRUNCATE ignores policies, REFERENCES lets a key probe other tenants, TRIGGER runs code.
	rows, err := owner.Query(ctx, `
		SELECT c.relname || ': ' || p FROM pg_class c, unnest(ARRAY['TRUNCATE', 'REFERENCES', 'TRIGGER']) p
		WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p', 'v')
		  AND has_table_privilege('erp_app', c.oid, p)`)
	if err != nil {
		t.Fatal(err)
	}
	privileges, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if problems = append(problems, privileges...); len(problems) > 0 {
		t.Fatalf("the API role can get around row level security: %v", problems)
	}

	attempts := []string{
		`SET LOCAL row_security = off`, // allowed, but then the next query fails instead of seeing all
		`SET LOCAL ROLE erp_owner`,
		`ALTER TABLE companies DISABLE ROW LEVEL SECURITY`,
		`ALTER TABLE companies NO FORCE ROW LEVEL SECURITY`,
		`DROP POLICY tenant_read ON companies`,
		`CREATE POLICY everything ON companies USING (true)`,
		`TRUNCATE companies`,
		`CREATE TABLE public.leak (id int)`,
	}
	for _, sql := range attempts {
		err := inView(ctx, view{"tenant A", db.Tenant, tenantA, "", false}, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, sql)
			if err == nil && strings.HasPrefix(sql, "SET LOCAL row_security") {
				_, err = tx.Exec(ctx, `SELECT count(*) FROM companies`)
			}
			return err
		})
		if err == nil {
			t.Errorf("the API role ran %q", sql)
		}
	}
}
