// Package db holds the connection, the migrations and tenant scoping.
package db

import (
	"context"
	"embed"
	"io/fs"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Context is what a transaction may see. The Row Level Security policies read it.
type Context string

const (
	Tenant     Context = "app.tenant_id"   // one tenant's data
	Account    Context = "app.account_id"  // one person's own account and memberships
	Email      Context = "app.email"       // the account with this email, for login and invitations
	Domain     Context = "app.domain"      // the website on this domain
	Site       Context = "app.site"        // what one tenant's website has published, see ARCHITECTURE.md
	Worker     Context = "app.worker"      // "on": the event queue, old idempotency keys, and which companies use a plugin, of all tenants
	tenantSlug Context = "app.tenant_slug" // the tenant with this slug
)

// apiLimits stop one stuck request from holding a connection that others wait for.
var apiLimits = map[string]string{
	"lock_timeout":                        "5s",
	"statement_timeout":                   "30s",
	"idle_in_transaction_session_timeout": "60s",
}

// NewAPIPool connects with apiLimits; a value set in the url wins. Migrations and operator
// commands may take longer, so they use pgxpool.New.
func NewAPIPool(ctx context.Context, url string) (*pgxpool.Pool, error) {
	config, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	params := config.ConnConfig.RuntimeParams
	for name, value := range apiLimits {
		// The url can also set it as options=-c name=value.
		if params[name] == "" && !strings.Contains(params["options"], name) {
			params[name] = value
		}
	}
	return pgxpool.NewWithConfig(ctx, config)
}

// Maintenance "on" opens the encrypted columns of every tenant and account, for erp reencrypt.
// The policies name the table owner, so the API role sees nothing in this context.
const Maintenance Context = "app.maintenance"

// Enter gives tx exactly one context and clears the others, so the rights of two
// contexts never add up. It ends with the transaction.
func Enter(ctx context.Context, tx pgx.Tx, to Context, value string) error {
	_, err := tx.Exec(ctx, `
		SELECT set_config(c, CASE WHEN c = $1 THEN $2 ELSE '' END, true)
		FROM unnest(ARRAY['app.tenant_id', 'app.account_id', 'app.email', 'app.tenant_slug',
		                  'app.domain', 'app.site', 'app.worker', 'app.maintenance', 'app.company_id', 'app.all_companies']) c`, string(to), value)
	return err
}

// EnterCompany narrows the current context to one company, which opens the tables that
// use isolate_company. Call it after the check that the caller may enter. Enter clears it.
func EnterCompany(ctx context.Context, tx pgx.Tx, companyID string) error {
	_, err := tx.Exec(ctx, `SELECT set_config('app.company_id', $1, true), set_config('app.all_companies', '', true)`, companyID)
	return err
}

// OpenCompanies opens, read only, the tables with a policy all_companies for every company of
// the current tenant. The caller's permissions are not checked, so the query itself must
// limit the rows to what the caller may see. Enter and EnterCompany clear it.
// A rolled-back savepoint restores it, so do not call EnterCompany in a nested transaction after this.
func OpenCompanies(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT set_config('app.all_companies', 'on', true)`)
	return err
}

// With runs fn in a transaction that has one context.
func With(ctx context.Context, pool *pgxpool.Pool, to Context, value string, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := Enter(ctx, tx, to, value); err != nil {
			return err
		}
		return fn(tx)
	})
}

// TenantBySlug returns the id of a tenant, for operator commands.
func TenantBySlug(ctx context.Context, pool *pgxpool.Pool, slug string) (id string, err error) {
	err = With(ctx, pool, tenantSlug, slug, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT id::text FROM tenants WHERE slug = $1`, slug).Scan(&id)
	})
	return id, err
}

// Migrate applies all pending migrations. Connect as the table owner, not as the API role.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	files, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return err
	}
	conn := stdlib.OpenDBFromPool(pool)
	defer conn.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, conn, files)
	if err != nil {
		return err
	}
	_, err = provider.Up(ctx)
	return err
}
