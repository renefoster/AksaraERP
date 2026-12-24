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
	"mime"
	"net/http"
	"runtime/debug"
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
	// Site is public: no login. {domain} in the path names the website, and the handler
	// sees only rows with a policy for the context db.Site. Plugins only, GET only.
	Site
)

const sitePrefix = "/v1/sites/{domain}/"

type Route struct {
	Method, Path string
	Permission   string
	Scope        Scope
	NeedsKey     bool // refuse requests without an Idempotency-Key; for everything that posts
	WhenInactive bool // allow writes while the company is inactive
	NeedsMFA     bool // refuse sessions without two-factor login; a sensitive permission implies it
	Status       int  // success status, 200 by default
	// CompanyOf, only for scope Member, finds the company of the caller's own record and must
	// refuse everyone else. The request then enters it, with the same checks as scope Company.
	CompanyOf func(*Ctx) (string, error)
	Do        func(*Ctx) (any, error)
	plugin    string // the company must have this plugin switched on; set by Handle
}

// Ctx is one authorized request. Everything in it runs in one transaction.
type Ctx struct {
	context.Context
	Tx        pgx.Tx
	User      *Principal
	CompanyID string        // set for Company scope
	Request   *http.Request // nil when the worker delivers an event
	router    *registry
	depth     int // events published by listeners of events
	after     []func(context.Context)
	refused   error // set by KeepChanges
}

// Identity resolves who is calling; the platform module implements it.
type Identity interface {
	// Authenticate finds the session of the account that tx is in.
	Authenticate(ctx context.Context, tx pgx.Tx, accountID, secret string) (*Principal, error)
	// EnterTenant moves tx from the account to the tenant and loads the caller's grants.
	EnterTenant(ctx context.Context, tx pgx.Tx, p *Principal, tenantID string) error
}

// Router registers routes and event listeners, for the core or for one plugin.
type Router struct {
	*registry
	plugin string
}

type registry struct {
	pool      *pgxpool.Pool
	id        Identity
	siteLimit *Limiter
	mux       *http.ServeMux
	routes    []Route
	inTx      map[string][]listener
	later     map[string][]listener
}

func NewRouter(pool *pgxpool.Pool, id Identity, siteLimit *Limiter) *Router {
	return &Router{registry: &registry{pool: pool, id: id, siteLimit: siteLimit, mux: http.NewServeMux(),
		inTx: map[string][]listener{}, later: map[string][]listener{}}}
}

// ForPlugin returns the router to give to a plugin. Everything registered through it
// works only in companies that have the plugin switched on.
func (r *Router) ForPlugin(key string) *Router { return &Router{r.registry, key} }

// requestTimeout includes the wait for a connection. It must stay below the server's WriteTimeout.
const requestTimeout = 45 * time.Second

func (r *Router) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	ctx, cancel := context.WithTimeout(req.Context(), requestTimeout)
	defer cancel()
	r.mux.ServeHTTP(w, req.WithContext(ctx))
}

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
	if r.plugin != "" {
		panic(pattern + ": a plugin cannot have routes without access rules; use scope Site")
	}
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
	case (route.Permission == "") != (route.Scope == Member || route.Scope == Account || route.Scope == Site):
		panic(name + ": needs a permission, or scope Member, Account or Site without one")
	case hasCompany != (route.Scope == Company):
		panic(name + ": scope Company and {company} in the path go together")
	case strings.HasPrefix(route.Path, sitePrefix) != (route.Scope == Site):
		panic(name + ": scope Site and a path under " + sitePrefix + " go together")
	case route.Scope == Site && (r.plugin == "" || route.Method != http.MethodGet):
		panic(name + ": only plugins have site routes, and only GET")
	case r.plugin != "" && route.Scope != Company && route.Scope != Site && route.CompanyOf == nil:
		panic(name + ": a plugin route needs scope Company or Site, or Member with CompanyOf")
	case route.CompanyOf != nil && route.Scope != Member:
		panic(name + ": CompanyOf needs scope Member")
	case route.NeedsMFA && (route.Scope == Account || route.Scope == Site):
		panic(name + ": NeedsMFA works only inside a tenant")
	case route.NeedsKey && (route.Scope == Account || route.Method == http.MethodGet):
		panic(name + ": only writes inside a tenant can need an idempotency key")
	}
	route.plugin = r.plugin
	if route.Status == 0 {
		route.Status = http.StatusOK
	}
	r.routes = append(r.routes, route)
	r.mux.HandleFunc(name, func(w http.ResponseWriter, req *http.Request) {
		run := r.run
		if route.Scope == Site {
			run = r.runSite
		}
		out, err := run(route, req)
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
	c := &Ctx{Context: ctx, Request: req, router: r.registry}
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
			if (route.NeedsMFA || Sensitive(route.Permission)) && !c.User.MFA {
				return errNeedsMFA
			}
			if req.Method != http.MethodGet {
				out, err = c.once(route)
				return err
			}
		}
		out, err = route.Do(c)
		if err != nil && err == c.refused {
			return nil
		}
		return err
	})
	if err == nil && c.refused != nil {
		return nil, c.refused
	}
	if err == nil {
		c.committed()
	}
	return out, err
}

// KeepChanges makes the request fail with err but still saves what it changed, to count
// failed attempts. Only for routes with scope Account: return its result directly.
func (c *Ctx) KeepChanges(err error) error {
	c.refused = err
	return err
}

func (c *Ctx) committed() {
	for _, fn := range c.after {
		Background(fn)
	}
}

// AfterCommit runs fn in the background once the request's changes are saved.
func (c *Ctx) AfterCommit(fn func(context.Context)) { c.after = append(c.after, fn) }

// Background runs fn without making the client wait.
// shortcut: work is lost if the process stops meanwhile, use Event.Later when that matters.
func Background(fn func(context.Context)) {
	go func() {
		defer func() {
			if p := recover(); p != nil { // one bad job must not stop the server
				slog.Error("background job panicked", "panic", p, "stack", string(debug.Stack()))
			}
		}()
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
		if route.CompanyOf == nil {
			return nil
		}
		id, err := route.CompanyOf(c)
		if err != nil {
			return err
		}
		return c.enterCompany(route, id)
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
	return c.enterCompany(route, id)
}

// Require checks a permission on top of the route's own, for a change that needs more
// depending on the data. A sensitive permission also needs two-factor login.
func (c *Ctx) Require(perm string) error {
	if !c.User.Can(perm, c.CompanyID) {
		return Forbidden("you need the permission " + perm)
	}
	if Sensitive(perm) && !c.User.MFA {
		return errNeedsMFA
	}
	return nil
}

func (c *Ctx) enterCompany(route Route, id string) error {
	c.CompanyID = id
	var active, pluginOn bool
	err := c.Tx.QueryRow(c, `
		SELECT active, EXISTS (SELECT 1 FROM company_plugins p WHERE p.company_id = c.id AND p.plugin = $2)
		FROM companies c WHERE id = $1`, id, route.plugin).Scan(&active, &pluginOn)
	if err != nil {
		return err
	}
	if route.plugin != "" && !pluginOn {
		return &Error{Status: http.StatusForbidden, Code: "plugin_disabled", Message: "this company has not switched on the plugin " + route.plugin}
	}
	if !active && route.Method != http.MethodGet && !route.WhenInactive {
		return Conflict("company_inactive", "this company is inactive and read-only")
	}
	return db.EnterCompany(c, c.Tx, id)
}

// Audit records a change made by the caller, in the same transaction as the change.
// For a sensitive entity it records which fields changed, but not their values.
func (c *Ctx) Audit(action, entity, entityID string, before, after any) error {
	if Sensitive(entity) {
		var err error
		if before, after, err = redact(before, after); err != nil {
			return err
		}
	}
	b, err := jsonOrNil(before)
	if err != nil {
		return err
	}
	a, err := jsonOrNil(after)
	if err != nil {
		return err
	}
	_, err = c.Tx.Exec(c, `
		INSERT INTO audit_log (tenant_id, member_id, company_id, action, entity, entity_id, before, after, actor)
		VALUES ($1, nullif($2, '')::uuid, nullif($3, '')::uuid, $4, $5, $6, $7::jsonb, $8::jsonb, $9)`,
		c.User.TenantID, c.User.MemberID, c.CompanyID, action, entity, entityID, b, a, c.User.Actor)
	return err
}

// redact keeps the names of the fields that differ and hides every value.
func redact(before, after any) (b, a any, err error) {
	var fields [2]map[string]json.RawMessage
	for i, v := range []any{before, after} {
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, nil, err
		}
		if err := json.Unmarshal(raw, &fields[i]); err != nil {
			return nil, nil, fmt.Errorf("a sensitive audit value must be an object: %w", err)
		}
	}
	var hidden [2]any
	for i, own := range fields {
		if own == nil {
			continue
		}
		out := map[string]string{}
		for name, v := range own {
			if other, ok := fields[1-i][name]; !ok || string(other) != string(v) {
				out[name] = "[hidden]"
			}
		}
		hidden[i] = out
	}
	return hidden[0], hidden[1], nil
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

// CheckVersion refuses a change based on an older copy of the record. The client sends
// the updated_at it has seen in the If-Match header.
func (c *Ctx) CheckVersion(current time.Time) error {
	header := c.Request.Header.Get("If-Match")
	if header == "" {
		return &Error{Status: http.StatusPreconditionRequired, Code: "version_required", Message: "send the record's updated_at in the If-Match header"}
	}
	seen, err := time.Parse(time.RFC3339Nano, strings.Trim(header, `"`))
	if err != nil {
		return BadRequest("If-Match must be the record's updated_at")
	}
	if !seen.Equal(current) {
		return Conflict("changed", "someone else changed this record; load it again")
	}
	return nil
}

// Decode reads the request body into v. Fields missing from the body keep their value.
func (c *Ctx) Decode(v any) error { return Decode(c.Request, v) }

func Decode(req *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, req.Body, maxBody))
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

// File is an answer that is a download instead of JSON. Only for GET routes.
type File struct {
	Name, Type string
	Body       []byte
}

func respond(w http.ResponseWriter, req *http.Request, status int, out any, err error) {
	if err != nil {
		e := toError(err)
		if e == nil || e.Code == codeBusy {
			level := slog.LevelError
			if errors.Is(err, context.Canceled) { // the client left
				level = slog.LevelInfo
			}
			slog.Log(req.Context(), level, "request failed", "method", req.Method, "path", req.URL.Path, "error", err)
		}
		if e == nil {
			e = &Error{Status: http.StatusInternalServerError, Code: "internal", Message: "something went wrong"}
		}
		if e.Code == codeBusy {
			w.Header().Set("Retry-After", "5")
		}
		status, out = e.Status, map[string]any{"error": e}
	}
	w.Header().Set("Cache-Control", "no-store")
	if file, ok := out.(File); ok {
		w.Header().Set("Content-Type", file.Type)
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": file.Name}))
		w.WriteHeader(status)
		w.Write(file.Body)
		return
	}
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
