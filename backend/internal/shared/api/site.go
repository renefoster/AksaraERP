package api

import (
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"erp/internal/db"
)

// runSite answers a visitor of a tenant's website. An unknown domain, a suspended tenant,
// an inactive company and a plugin that is off all look the same: not found.
func (r *Router) runSite(route Route, req *http.Request) (out any, err error) {
	if err := r.siteLimit.check(req); err != nil {
		return nil, err
	}
	ctx := req.Context()
	c := &Ctx{Context: ctx, Request: req, User: &Principal{Actor: ByCustomer}, router: r.registry}
	domain := strings.TrimSuffix(strings.ToLower(req.PathValue("domain")), ".")
	err = db.With(ctx, r.pool, db.Domain, domain, func(tx pgx.Tx) error {
		c.Tx = tx
		err := tx.QueryRow(ctx, `SELECT tenant_id::text, company_id::text FROM site_domains WHERE domain = $1`, domain).
			Scan(&c.User.TenantID, &c.CompanyID)
		if err != nil {
			return err
		}
		if err := db.Enter(ctx, tx, db.Tenant, c.User.TenantID); err != nil {
			return err
		}
		var open bool
		err = tx.QueryRow(ctx, `
			SELECT t.active AND c.active AND EXISTS (SELECT 1 FROM company_plugins p WHERE p.company_id = c.id AND p.plugin = $2)
			FROM companies c JOIN tenants t ON t.id = c.tenant_id WHERE c.id = $1`, c.CompanyID, route.plugin).Scan(&open)
		if err != nil {
			return err
		}
		if !open {
			return NotFound()
		}
		// From here on the tenant's own tables are closed again.
		if err := db.Enter(ctx, tx, db.Site, c.User.TenantID); err != nil {
			return err
		}
		if err := db.EnterCompany(ctx, tx, c.CompanyID); err != nil {
			return err
		}
		out, err = route.Do(c)
		return err
	})
	if err == nil {
		c.committed()
	}
	return out, err
}
