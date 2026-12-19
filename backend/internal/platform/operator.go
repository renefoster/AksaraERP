package platform

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"erp/internal/db"
	"erp/internal/shared/api"
)

// The functions in this file are for the platform operator. They need the table
// owner's connection; the API role has no rights for them.

type NewTenant struct {
	Slug, Name            string
	OwnerEmail, OwnerName string
	Password              string // generated when empty
}

// Provision creates a tenant with its first company, the built-in roles, an owner and
// the standard plugins of the catalogue.
// The password is empty when the owner already has an account, which keeps its own.
func Provision(ctx context.Context, owner *pgxpool.Pool, catalogue []Plugin, in NewTenant) (tenantID, password string, err error) {
	email, name := normalizeEmail(in.OwnerEmail), strings.TrimSpace(in.OwnerName)
	f := api.Fields{}
	checkEmail(f, email)
	checkName(f, name)
	if in.Password == "" {
		in.Password = rand.Text()
	}
	checkPassword(f, "password", in.Password)
	if err := f.Err(); err != nil {
		return "", "", fmt.Errorf("%w %v", err, f)
	}
	err = db.With(ctx, owner, db.Email, email, func(tx pgx.Tx) error {
		var accountID string
		err := tx.QueryRow(ctx, `SELECT id::text FROM accounts WHERE email = $1`, email).Scan(&accountID)
		if errors.Is(err, pgx.ErrNoRows) {
			password = in.Password
			passwordHash, hashErr := hashPassword(password)
			if hashErr != nil {
				return hashErr
			}
			err = tx.QueryRow(ctx, `INSERT INTO accounts (email, name, password_hash) VALUES ($1, $2, $3) RETURNING id::text`,
				email, name, passwordHash).Scan(&accountID)
		}
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT gen_random_uuid()::text`).Scan(&tenantID); err != nil {
			return err
		}
		if err := db.Enter(ctx, tx, db.Tenant, tenantID); err != nil {
			return err
		}
		b := &pgx.Batch{}
		b.Queue(`INSERT INTO tenants (id, slug, name) VALUES ($1, $2, $3)`, tenantID, in.Slug, in.Name)
		b.Queue(`INSERT INTO companies (tenant_id, code, name) VALUES ($1, 'MAIN', $2)`, tenantID, in.Name)
		b.Queue(`INSERT INTO roles (tenant_id, name, description, kind) VALUES
			($1, 'Owner', 'Full access', 'owner'),
			($1, 'Administrator', 'Full access, except managing owners', 'admin'),
			($1, 'Viewer', 'Read only', 'viewer')`, tenantID)
		b.Queue(`INSERT INTO members (tenant_id, account_id) VALUES ($1, $2)`, tenantID, accountID)
		b.Queue(`INSERT INTO member_roles (tenant_id, member_id, role_id)
			SELECT $1, m.id, r.id FROM members m, roles r WHERE r.kind = 'owner'`, tenantID)
		for _, p := range catalogue {
			if p.Standard {
				b.Queue(`INSERT INTO tenant_plugins (tenant_id, plugin) VALUES ($1, $2)`, tenantID, p.Key)
				b.Queue(`INSERT INTO company_plugins (tenant_id, company_id, plugin) SELECT $1, id, $2 FROM companies`, tenantID, p.Key)
			}
		}
		return tx.SendBatch(ctx, b).Close()
	})
	if api.IsDBCode(err, "23505") {
		err = errors.New("the slug is taken")
	}
	return tenantID, password, err
}

func inTenant(ctx context.Context, owner *pgxpool.Pool, slug string, fn func(tx pgx.Tx, tenantID string) error) error {
	id, err := db.TenantBySlug(ctx, owner, slug)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("no tenant %q", slug)
	}
	if err != nil {
		return err
	}
	return db.With(ctx, owner, db.Tenant, id, func(tx pgx.Tx) error { return fn(tx, id) })
}

// SetTenantActive suspends or resumes a tenant. Its data stays.
func SetTenantActive(ctx context.Context, owner *pgxpool.Pool, slug string, active bool) error {
	return inTenant(ctx, owner, slug, func(tx pgx.Tx, id string) error {
		_, err := tx.Exec(ctx, `UPDATE tenants SET active = $2, updated_at = now() WHERE id = $1`, id, active)
		return err
	})
}

// GrantPlugin makes a plugin available to a tenant; companies then switch it on.
func GrantPlugin(ctx context.Context, owner *pgxpool.Pool, catalogue []Plugin, slug, key string) error {
	if !slices.ContainsFunc(catalogue, func(p Plugin) bool { return p.Key == key }) {
		return fmt.Errorf("no plugin %q", key)
	}
	return inTenant(ctx, owner, slug, func(tx pgx.Tx, id string) error {
		_, err := tx.Exec(ctx, `INSERT INTO tenant_plugins (tenant_id, plugin) VALUES ($1, $2) ON CONFLICT DO NOTHING`, id, key)
		return err
	})
}

// RevokePlugin takes a plugin away and switches it off in every company. Its data stays.
func RevokePlugin(ctx context.Context, owner *pgxpool.Pool, catalogue []Plugin, slug, key string) error {
	return inTenant(ctx, owner, slug, func(tx pgx.Tx, id string) error {
		for _, p := range catalogue {
			if !slices.Contains(p.Requires, key) {
				continue
			}
			var granted bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_plugins WHERE plugin = $1)`, p.Key).Scan(&granted); err != nil {
				return err
			}
			if granted {
				return fmt.Errorf("revoke %q first, it needs %q", p.Key, key)
			}
		}
		tag, err := tx.Exec(ctx, `DELETE FROM tenant_plugins WHERE plugin = $1`, key)
		if err == nil && tag.RowsAffected() == 0 {
			err = fmt.Errorf("the tenant does not have %q", key)
		}
		return err
	})
}

// ResetMFA switches two-factor login off for someone who lost their phone, and logs them
// out everywhere. Check who is asking first: this removes the second lock on the account.
func ResetMFA(ctx context.Context, owner *pgxpool.Pool, email string) error {
	email = normalizeEmail(email)
	return db.With(ctx, owner, db.Email, email, func(tx pgx.Tx) error {
		var id string
		err := tx.QueryRow(ctx, `SELECT id::text FROM accounts WHERE email = $1`, email).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("no account %q", email)
		}
		if err != nil {
			return err
		}
		if err := db.Enter(ctx, tx, db.Account, id); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM account_mfa WHERE account_id = $1`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("%q does not use two-factor login", email)
		}
		_, err = tx.Exec(ctx, `DELETE FROM sessions WHERE account_id = $1`, id)
		return err
	})
}
