// Package platform holds what every tenant has: accounts, members, roles, plugins and the audit log.
package platform

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"erp/internal/shared/api"
	"erp/internal/shared/crud"
	"erp/internal/shared/mail"
)

// Config is what the platform needs from the outside.
type Config struct {
	Pool           *pgxpool.Pool
	Plugins        []Plugin // a plugin comes after the ones it requires
	Mail           mail.Sender
	AppURL         string // where links in emails point
	LoginsPerMin   int    // per client address, for the login and password routes
	SitePerMin     int    // per client address, for the tenants' public websites
	ClientIPHeader string // see api.NewLimiter
}

type module struct{ Config }

type Tenant struct {
	ID   string `json:"id" db:"id"`
	Slug string `json:"slug" db:"slug"`
	TenantInput
	CreatedAt time.Time `json:"created_at" db:"created_at"`
	UpdatedAt time.Time `json:"updated_at" db:"updated_at"`
}

type TenantInput struct {
	Name string `json:"name" db:"name"`
}

func (in *TenantInput) Validate() error {
	in.Name = strings.TrimSpace(in.Name)
	f := api.Fields{}
	checkName(f, in.Name)
	return f.Err()
}

var tenants = &crud.Store[Tenant, TenantInput, *TenantInput]{Entity: "tenant", Table: "tenants", Order: "name"}

type auditEntry struct {
	ID        int64           `json:"id" db:"id"`
	Actor     string          `json:"actor" db:"actor"`
	MemberID  *string         `json:"member_id" db:"member_id"` // only for the actor "member"
	CompanyID *string         `json:"company_id" db:"company_id"`
	Action    string          `json:"action" db:"action"`
	Entity    string          `json:"entity" db:"entity"`
	EntityID  string          `json:"entity_id" db:"entity_id"`
	Before    json.RawMessage `json:"before" db:"before"`
	After     json.RawMessage `json:"after" db:"after"`
	CreatedAt time.Time       `json:"created_at" db:"created_at"`
}

// readOnly is the input of a table that clients cannot write.
type readOnly struct{}

func (*readOnly) Validate() error { return nil }

var auditLog = &crud.Store[auditEntry, readOnly, *readOnly]{
	Entity: "audit", Table: "audit_log", Order: "id DESC",
	Filters: []string{"entity", "entity_id", "member_id", "company_id", "action", "actor"},
}

func Register(r *api.Router, config Config) {
	m := &module{config}
	limit := api.NewLimiter(config.LoginsPerMin, config.ClientIPHeader)
	r.Public("POST /v1/auth/login", limit.Wrap(m.login))
	r.Public("POST /v1/auth/forgot-password", limit.Wrap(m.forgotPassword))
	r.Public("POST /v1/auth/reset-password", limit.Wrap(m.resetPassword))
	r.Public("POST /v1/auth/accept-invitation", limit.Wrap(m.acceptInvitation))

	r.Handle(api.Route{Method: "POST", Path: "/v1/auth/logout", Scope: api.Account, Do: logout})
	r.Handle(api.Route{Method: "GET", Path: "/v1/me", Scope: api.Account, Do: getMe})
	r.Handle(api.Route{Method: "PATCH", Path: "/v1/me", Scope: api.Account, Do: updateMe})
	r.Handle(api.Route{Method: "PUT", Path: "/v1/me/password", Scope: api.Account, Do: changeOwnPassword})
	r.Handle(api.Route{Method: "POST", Path: "/v1/me/mfa", Scope: api.Account, Do: startMFA})
	r.Handle(api.Route{Method: "POST", Path: "/v1/me/mfa/confirm", Scope: api.Account, Do: confirmMFA})
	r.Handle(api.Route{Method: "POST", Path: "/v1/me/mfa/disable", Scope: api.Account, Do: disableMFA})
	r.Handle(api.Route{Method: "GET", Path: "/v1/me/tenants", Scope: api.Account, Do: myTenants})

	r.Handle(api.Route{Method: "GET", Path: "/v1/access", Scope: api.Member, Do: access(r)})
	r.Handle(api.Route{Method: "GET", Path: "/v1/tenant", Permission: "tenant.read",
		Do: func(c *api.Ctx) (any, error) { return tenants.Get(c, c.User.TenantID) }})
	r.Handle(api.Route{Method: "PATCH", Path: "/v1/tenant", Permission: "tenant.update",
		Do: func(c *api.Ctx) (any, error) { return tenants.UpdateFromBody(c, c.User.TenantID) }})
	registerMembers(r)
	m.registerInvitations(r)
	registerRoles(r)
	registerPlugins(r, config.Plugins)
	r.Handle(api.Route{Method: "GET", Path: "/v1/audit-log", Permission: "audit.read",
		Do: func(c *api.Ctx) (any, error) { return auditLog.List(c) }})
}

// access tells a client what the caller may do, with built-in roles written out.
func access(r *api.Router) func(*api.Ctx) (any, error) {
	return func(c *api.Ctx) (any, error) {
		grants := make([]api.Grant, len(c.User.Grants))
		for i, g := range c.User.Grants {
			grants[i] = api.Grant{CompanyID: g.CompanyID, Kind: g.Kind, Permissions: []string{}}
			for _, perm := range r.Permissions() {
				if g.Has(perm) {
					grants[i].Permissions = append(grants[i].Permissions, perm)
				}
			}
		}
		return map[string]any{"tenant_id": c.User.TenantID, "member_id": c.User.MemberID, "grants": grants}, nil
	}
}
