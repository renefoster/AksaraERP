package db_test

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"erp/internal/db"
	"erp/internal/db/dbtest"
)

const (
	tenantA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	tenantB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
)

var owner, app *pgxpool.Pool

func TestMain(m *testing.M) {
	ctx := context.Background()
	owner, app = dbtest.Open()
	for _, id := range []string{tenantA, tenantB} {
		err := db.With(ctx, owner, db.Tenant, id, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, slug, name) VALUES ($1, $2, 'T')`, id, "t-"+id[:1]); err != nil {
				return err
			}
			// The company reuses the tenant's id to keep the tests short.
			_, err := tx.Exec(ctx, `INSERT INTO companies (id, tenant_id, code, name) VALUES ($1, $1, 'MAIN', 'Main')`, id)
			return err
		})
		if err != nil {
			panic(err)
		}
	}
	os.Exit(m.Run())
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code {
		t.Fatalf("want SQLSTATE %s, got %v", code, err)
	}
}

func TestTenantSeesOnlyItsOwnRows(t *testing.T) {
	ctx := t.Context()
	for _, table := range []string{"tenants", "companies"} {
		var ids []string
		err := db.With(ctx, app, db.Tenant, tenantA, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT id::text FROM `+table)
			if err != nil {
				return err
			}
			ids, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(ids) != 1 || ids[0] != tenantA {
			t.Fatalf("%s: tenant A sees %v", table, ids)
		}
	}
}

func TestCannotWriteToAnotherTenant(t *testing.T) {
	ctx := t.Context()
	err := db.With(ctx, app, db.Tenant, tenantA, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE companies SET name = 'hacked' WHERE id = $1`, tenantB)
		if err == nil && tag.RowsAffected() != 0 {
			t.Error("updated another tenant's company")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	err = db.With(ctx, app, db.Tenant, tenantA, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO companies (tenant_id, code, name) VALUES ($1, 'X', 'X')`, tenantB)
		return err
	})
	wantCode(t, err, "42501") // row-level security violation
}

func TestCannotReferenceAnotherTenantsCompany(t *testing.T) {
	ctx := t.Context()
	err := db.With(ctx, app, db.Tenant, tenantA, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO branches (tenant_id, company_id, code, name) VALUES ($1, $2, 'X', 'X')`, tenantA, tenantB)
		return err
	})
	wantCode(t, err, "23503") // foreign key violation
}

func TestQueryWithoutTenantFails(t *testing.T) {
	ctx := t.Context()
	conn, err := app.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SELECT * FROM companies`); err == nil {
		t.Fatal("query without a tenant succeeded")
	}
	// Same connection after a tenant transaction: the setting must not linger.
	if _, err := conn.Exec(ctx, `BEGIN; SELECT set_config('app.tenant_id', '`+tenantA+`', true); COMMIT`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `SELECT * FROM companies`); err == nil {
		t.Fatal("tenant leaked into the next query on the connection")
	}
}

// Guards every future migration: a new table without tenant isolation fails here.
func TestEveryTableIsIsolated(t *testing.T) {
	ctx := t.Context()
	rows, err := owner.Query(ctx, `
		SELECT c.relname FROM pg_class c
		WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p')
		  AND c.relname <> 'goose_db_version'
		  AND NOT (c.relrowsecurity AND c.relforcerowsecurity
		           AND EXISTS (SELECT 1 FROM pg_policy p WHERE p.polrelid = c.oid))`)
	if err != nil {
		t.Fatal(err)
	}
	bad, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(bad) > 0 {
		t.Fatalf("tables without forced row level security: %v", bad)
	}
	var views []string
	rows, err = owner.Query(ctx, `
		SELECT relname FROM pg_class WHERE relnamespace = 'public'::regnamespace AND relkind IN ('v', 'm')
		  AND NOT coalesce(reloptions @> ARRAY['security_invoker=true'], false)`)
	if err == nil {
		views, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil || len(views) > 0 {
		t.Fatalf("views that bypass row level security: %v (%v)", views, err)
	}
	var bypass bool
	if err := app.QueryRow(ctx, `SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = current_user`).Scan(&bypass); err != nil {
		t.Fatal(err)
	}
	if bypass {
		t.Fatal("the API role bypasses row level security")
	}
}

// Guards every future migration: a new table with company data must use isolate_company,
// unless it is listed here because it is read for the whole tenant.
func TestCompanyTablesAreIsolatedPerCompany(t *testing.T) {
	ctx := t.Context()
	rows, err := owner.Query(ctx, `
		SELECT c.relname FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid AND a.attname = 'company_id' AND NOT a.attisdropped
		WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p')
		  AND NOT EXISTS (SELECT 1 FROM pg_policy p WHERE p.polrelid = c.oid AND p.polname = 'company_isolation')
		  AND c.relname <> ALL (ARRAY['branches', 'member_roles', 'invitations', 'company_plugins', 'audit_log', 'event_queue', 'site_domains'])`)
	if err != nil {
		t.Fatal(err)
	}
	if bad, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || len(bad) > 0 {
		t.Fatalf("company tables without isolate_company: %v (%v)", bad, err)
	}
}

// Contexts must not add up: an account's memberships elsewhere stay invisible inside a tenant.
func TestEnterReplacesTheContext(t *testing.T) {
	ctx := t.Context()
	var account string
	email := strings.ToLower(rand.Text()) + "@example.com"
	err := db.With(ctx, app, db.Email, email, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `INSERT INTO accounts (email, name, password_hash) VALUES ($1, 'X', '-') RETURNING id::text`, email).Scan(&account)
	})
	if err != nil {
		t.Fatal(err)
	}
	count := func(tx pgx.Tx, want int) error {
		var n int
		err := tx.QueryRow(ctx, `SELECT count(*) FROM members WHERE account_id = $1`, account).Scan(&n)
		if err == nil && n != want {
			t.Errorf("want %d visible members, got %d", want, n)
		}
		return err
	}
	for _, id := range []string{tenantA, tenantB} {
		err := db.With(ctx, app, db.Tenant, id, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO members (tenant_id, account_id) VALUES ($1, $2)`, id, account)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	err = db.With(ctx, app, db.Account, account, func(tx pgx.Tx) error {
		if err := count(tx, 2); err != nil {
			return err
		}
		if err := db.Enter(ctx, tx, db.Tenant, tenantA); err != nil {
			return err
		}
		return count(tx, 1)
	})
	if err != nil {
		t.Fatal(err)
	}
}
