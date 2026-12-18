// Package api is the HTTP layer shared by all modules: routing with mandatory
// permission checks, one tenant-scoped transaction per request, errors and audit.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"erp/internal/db"
)

// Scope says where the caller must hold the route's permission.
type Scope int

const (
	// Tenant needs the permission for the whole tenant.
	Tenant Scope = iota
	// Company needs it in the company named by {company} in the path.
	Company
	// AnyCompany needs it somewhere; the handler filters with CompaniesWith.
	AnyCompany
	// Member needs no permission, only membership of the tenant.
	Member
	// Account needs only a login. No tenant is chosen and only the caller's own account is visible.
	Account
)

type Route struct {
	Method, Path string
	Permission   string
	Scope        Scope
	Plugin       string // the company must have this plugin switched on
	WhenInactive bool   // allow writes while the company is inactive
	Status       int    // success status, 200 by default
	Do           func(*Ctx) (any, error)
}

// Ctx is one authorized request. Everything in it runs in one transaction.
type Ctx struct {
	context.Context
	Tx        pgx.Tx
	User      *Principal
	CompanyID string // set for Company scope
	Request   *http.Request
	after     []func(context.Context)
}

// Identity resolves who is calling; the platform module implements it.
type Identity interface {
	// Authenticate finds the session of the account that tx is in.
	Authenticate(ctx context.Context, tx pgx.Tx, accountID, secret string) (*Principal, error)
	// EnterTenant moves tx from the account to the tenant and loads the caller's grants.
	EnterTenant(ctx context.Context, tx pgx.Tx, p *Principal, tenantID string) error
}

type Router struct {
	pool   *pgxpool.Pool
	id     Identity
	mux    *http.ServeMux
	routes []Route
}

func NewRouter(pool *pgxpool.Pool, id Identity) *Router {
	return &Router{pool: pool, id: id, mux: http.NewServeMux()}
}

func (r *Router) ServeHTTP(w http.ResponseWriter, req *http.Request) { r.mux.ServeHTTP(w, req) }

func (r *Router) Routes() []Route { return r.routes }

// Permissions lists every permission used by a route, sorted.
func (r *Router) Permissions() []string {
	var perms []string
	for _, route := range r.routes {
		if route.Permission != "" {
			perms = append(perms, route.Permission)
		}
	}
	slices.Sort(perms)
	return slices.Compact(perms)
}

// Public registers a route that needs no login and manages its own transaction.
func (r *Router) Public(pattern string, do func(*http.Request) (any, error)) {
	r.mux.HandleFunc(pattern, func(w http.ResponseWriter, req *http.Request) {
		out, err := do(req)
		respond(w, req, http.StatusOK, out, err)
	})
}

// Handle registers a protected route. A route without a clear rule is a bug, so it panics.
func (r *Router) Handle(route Route) {
	name := route.Method + " " + route.Path
	hasCompany := strings.Contains(route.Path, "{company}")
	switch {
	case (route.Permission == "") != (route.Scope == Member || route.Scope == Account):
		panic(name + ": needs a permission, or scope Member or Account without one")
	case hasCompany != (route.Scope == Company):
		panic(name + ": scope Company and {company} in the path go together")
	case route.Plugin != "" && route.Scope != Company:
		panic(name + ": a plugin route needs scope Company")
	}
	if route.Status == 0 {
		route.Status = http.StatusOK
	}
	r.routes = append(r.routes, route)
	r.mux.HandleFunc(name, func(w http.ResponseWriter, req *http.Request) {
		out, err := r.run(route, req)
		respond(w, req, route.Status, out, err)
	})
}

func (r *Router) run(route Route, req *http.Request) (out any, err error) {
	// The token names its account, so the session lookup itself is already isolated.
	token, _ := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
	accountID, secret, ok := SplitToken(token)
	if !ok {
		return nil, Unauthorized("log in first")
	}
	ctx := req.Context()
	c := &Ctx{Context: ctx, Request: req}
	err = db.With(ctx, r.pool, db.Account, accountID, func(tx pgx.Tx) error {
		c.Tx = tx
		if c.User, err = r.id.Authenticate(ctx, tx, accountID, secret); err != nil {
			return err
		}
		if route.Scope != Account {
			tenantID, ok := ParseID(req.Header.Get("X-Tenant-ID"))
			if !ok {
				return &Error{Status: http.StatusBadRequest, Code: "tenant_required", Message: "send the tenant id in the X-Tenant-ID header"}
			}
			if err := r.id.EnterTenant(ctx, tx, c.User, tenantID); err != nil {
				return err
			}
			if err := c.authorize(route); err != nil {
				return err
			}
		}
		out, err = route.Do(c)
		return err
	})
	if err == nil {
		for _, fn := range c.after {
			Background(fn)
		}
	}
	return out, err
}

// AfterCommit runs fn in the background once the request's changes are saved.
func (c *Ctx) AfterCommit(fn func(context.Context)) { c.after = append(c.after, fn) }

// Background runs fn without making the client wait.
// shortcut: work is lost if the process stops meanwhile, use a job table when that matters.
func Background(fn func(context.Context)) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		fn(ctx)
	}()
}

// SplitToken reads "<uuid>.<secret>", the form of every token we hand out.
func SplitToken(token string) (id, secret string, ok bool) {
	id, secret, _ = strings.Cut(token, ".")
	id, ok = ParseID(id)
	return id, secret, ok && secret != ""
}

func (c *Ctx) authorize(route Route) error {
	denied := Forbidden("you need the permission " + route.Permission)
	switch route.Scope {
	case Member:
		return nil
	case Tenant:
		if !c.User.Can(route.Permission, "") {
			return denied
		}
		return nil
	case AnyCompany:
		if ids, all := c.User.CompaniesWith(route.Permission); !all && len(ids) == 0 {
			return denied
		}
		return nil
	}

	id, ok := ParseID(c.Request.PathValue("company"))
	if !ok {
		return NotFound()
	}
	if !c.User.Can(route.Permission, id) {
		return denied
	}
	c.CompanyID = id
	var active, pluginOn bool
	err := c.Tx.QueryRow(c, `
		SELECT active, EXISTS (SELECT 1 FROM company_plugins p WHERE p.company_id = c.id AND p.plugin = $2)
		FROM companies c WHERE id = $1`, id, route.Plugin).Scan(&active, &pluginOn)
	if err != nil {
		return err
	}
	if route.Plugin != "" && !pluginOn {
		return &Error{Status: http.StatusForbidden, Code: "plugin_disabled", Message: "this company has not switched on the plugin " + route.Plugin}
	}
	if !active && route.Method != http.MethodGet && !route.WhenInactive {
		return Conflict("company_inactive", "this company is inactive and read-only")
	}
	return nil
}

// Audit records a change made by the caller, in the same transaction as the change.
func (c *Ctx) Audit(action, entity, entityID string, before, after any) error {
	b, err := jsonOrNil(before)
	if err != nil {
		return err
	}
	a, err := jsonOrNil(after)
	if err != nil {
		return err
	}
	_, err = c.Tx.Exec(c, `
		INSERT INTO audit_log (tenant_id, member_id, company_id, action, entity, entity_id, before, after)
		VALUES ($1, $2, nullif($3, '')::uuid, $4, $5, $6, $7::jsonb, $8::jsonb)`,
		c.User.TenantID, c.User.MemberID, c.CompanyID, action, entity, entityID, b, a)
	return err
}

func jsonOrNil(v any) (*string, error) {
	if v == nil {
		return nil, nil
	}
	b, err := json.Marshal(v)
	s := string(b)
	return &s, err
}

// LockTenant serializes changes whose rule spans several rows, such as
// "a tenant always has an owner". Call it before reading those rows.
func (c *Ctx) LockTenant() error {
	_, err := c.Tx.Exec(c, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, c.User.TenantID)
	return err
}

// ID returns the {id} path value.
func (c *Ctx) ID() (string, error) {
	id, ok := ParseID(c.Request.PathValue("id"))
	if !ok {
		return "", NotFound()
	}
	return id, nil
}

// Decode reads the request body into v. Fields missing from the body keep their value.
func (c *Ctx) Decode(v any) error { return Decode(c.Request, v) }

func Decode(req *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, req.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return BadRequest("invalid JSON body: " + err.Error())
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return BadRequest("invalid JSON body: more than one value")
	}
	return nil
}

// Page reads ?limit and ?offset.
func (c *Ctx) Page() (limit, offset int, err error) {
	limit = 50
	for name, dst := range map[string]*int{"limit": &limit, "offset": &offset} {
		if s := c.Request.URL.Query().Get(name); s != "" {
			n, err := strconv.Atoi(s)
			if err != nil || n < 0 {
				return 0, 0, BadRequest(name + " must be a positive number")
			}
			*dst = n
		}
	}
	return min(limit, 200), offset, nil
}

// ParseID validates a UUID and returns it in its canonical form.
func ParseID(s string) (string, bool) {
	var id pgtype.UUID
	if err := id.Scan(s); err != nil {
		return "", false
	}
	return id.String(), true
}

func respond(w http.ResponseWriter, req *http.Request, status int, out any, err error) {
	if err != nil {
		e := toError(err)
		if e == nil {
			slog.Error("request failed", "method", req.Method, "path", req.URL.Path, "error", err)
			e = &Error{Status: http.StatusInternalServerError, Code: "internal", Message: "something went wrong"}
		}
		status, out = e.Status, map[string]any{"error": e}
	}
	w.Header().Set("Cache-Control", "no-store")
	if out == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	body, err := json.Marshal(out)
	if err != nil {
		slog.Error("encode response", "path", req.URL.Path, "error", err)
		http.Error(w, "something went wrong", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprintln(w, string(body))
}
