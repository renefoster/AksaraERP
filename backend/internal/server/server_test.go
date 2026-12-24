package server_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"erp/internal/db"
	"erp/internal/db/dbtest"
	"erp/internal/platform"
	"erp/internal/server"
	"erp/internal/shared/api"
	"erp/internal/shared/crud"
	"erp/internal/shared/mail"
	"erp/internal/shared/secret"
)

const password = "correct horse battery"

var (
	owner  *pgxpool.Pool
	app    *pgxpool.Pool
	mails  = make(chan mail.Message, 100)
	router *api.Router
	count  int
)

func TestMain(m *testing.M) {
	owner, app = dbtest.Open()
	if err := secret.SetKey(base64.StdEncoding.EncodeToString(make([]byte, 32))); err != nil {
		panic(err)
	}
	if _, err := owner.Exec(context.Background(), fakeTables); err != nil {
		panic(err)
	}
	router = server.New(config(1 << 30))
	os.Exit(m.Run())
}

func config(loginsPerMin int) platform.Config {
	return platform.Config{Pool: app, Plugins: fakePlugins, AppURL: "http://app", LoginsPerMin: loginsPerMin, SitePerMin: loginsPerMin,
		Mail: func(_ context.Context, m mail.Message) error { mails <- m; return nil }}
}

// mailToken waits for the next email to this address and returns the token in its link.
func mailToken(t *testing.T, to string) string {
	t.Helper()
	select {
	case m := <-mails:
		_, rest, _ := strings.Cut(m.Body, "token=")
		if m.To != to || rest == "" {
			t.Fatalf("unexpected mail: %+v", m)
		}
		return strings.Fields(rest)[0]
	case <-time.After(5 * time.Second):
		t.Fatal("no mail to " + to)
		return ""
	}
}

type obj = map[string]any

// client is a logged-in user.
type client struct {
	t      *testing.T
	token  string
	tenant string
}

// call sends a request, checks the status and returns the decoded body. Before a PATCH
// it reads the record, as a real client does, to send the version it is changing.
func (c client) call(status int, method, path string, body any) obj {
	c.t.Helper()
	header := map[string]string{}
	if method == "PATCH" {
		var seen obj
		json.Unmarshal(c.send("GET", path, nil, nil).Body.Bytes(), &seen)
		header["If-Match"], _ = seen["updated_at"].(string)
	}
	return c.callWith(header, status, method, path, body)
}

func (c client) callWith(header map[string]string, status int, method, path string, body any) obj {
	c.t.Helper()
	w := c.send(method, path, header, body)
	if w.Code != status {
		c.t.Fatalf("%s %s: want %d, got %d %s", method, path, status, w.Code, w.Body)
	}
	var out obj
	json.Unmarshal(w.Body.Bytes(), &out)
	return out
}

func (c client) send(method, path string, header map[string]string, body any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(method, path, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("X-Tenant-ID", c.tenant)
	for name, value := range header {
		req.Header.Set(name, value)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func (c client) wantError(status int, code, method, path string, body any) {
	c.t.Helper()
	got := c.call(status, method, path, body)["error"].(obj)["code"]
	if got != code {
		c.t.Fatalf("%s %s: want error %s, got %v", method, path, code, got)
	}
}

type tenant struct {
	client
	id, slug, company, ownerEmail, memberID string
}

func newTenant(t *testing.T) tenant {
	t.Helper()
	return newTenantFor(t, fmt.Sprintf("owner%d@example.com", count+1))
}

func newTenantFor(t *testing.T, email string) tenant {
	t.Helper()
	count++
	slug := fmt.Sprintf("tenant-%d", count)
	id, _, err := platform.Provision(t.Context(), owner, fakePlugins, platform.NewTenant{
		Slug: slug, Name: "Tenant", OwnerEmail: " " + strings.ToUpper(email), OwnerName: "Owner", Password: password})
	if err != nil {
		t.Fatal(err)
	}
	tn := tenant{id: id, slug: slug, ownerEmail: email, client: login(t, email, id)}
	tn.company = tn.call(200, "GET", "/v1/companies", nil)["data"].([]any)[0].(obj)["id"].(string)
	tn.memberID = tn.call(200, "GET", "/v1/access", nil)["member_id"].(string)
	return tn
}

func login(t *testing.T, email, tenantID string) client {
	t.Helper()
	out := client{t: t}.call(200, "POST", "/v1/auth/login", obj{"email": email, "password": password})
	return client{t, out["token"].(string), tenantID}
}

func (tn tenant) role(name string, perms ...string) string {
	tn.t.Helper()
	return tn.call(201, "POST", "/v1/roles", obj{"name": name, "permissions": perms})["id"].(string)
}

func (tn tenant) roleID(name string) string {
	tn.t.Helper()
	for _, r := range tn.call(200, "GET", "/v1/roles", nil)["data"].([]any) {
		if r.(obj)["name"] == name {
			return r.(obj)["id"].(string)
		}
	}
	tn.t.Fatalf("no role %s", name)
	return ""
}

// user invites someone with one role and logs them in; company "" means the whole tenant.
func (tn tenant) user(name, roleID, company string) (c client, memberID string) {
	tn.t.Helper()
	count++
	email := fmt.Sprintf("%s%d@example.com", name, count)
	tn.join(email, roleID, company)
	c = login(tn.t, email, tn.id)
	return c, c.call(200, "GET", "/v1/access", nil)["member_id"].(string)
}

func (tn tenant) join(email, roleID, company string) {
	tn.t.Helper()
	tn.call(201, "POST", "/v1/invitations", invitation(email, roleID, company))
	client{t: tn.t}.call(200, "POST", "/v1/auth/accept-invitation",
		obj{"token": mailToken(tn.t, email), "name": "New", "password": password})
}

func invitation(email, roleID, company string) obj {
	in := obj{"email": email, "role_id": roleID}
	if company != "" {
		in["company_id"] = company
	}
	return in
}

func assign(roleID, company string) obj {
	a := obj{"role_id": roleID}
	if company != "" {
		a["company_id"] = company
	}
	return obj{"data": []obj{a}}
}

func TestEveryRouteNeedsALogin(t *testing.T) {
	for _, token := range []string{"", "x.y", "00000000-0000-0000-0000-000000000000.secret"} {
		for _, r := range router.Routes() {
			if r.Scope == api.Site {
				continue
			}
			client{t, token, "00000000-0000-0000-0000-000000000000"}.wantError(401, "unauthorized", r.Method, r.Path, nil)
		}
	}
}

func TestEveryRouteChecksItsPermission(t *testing.T) {
	tn := newTenant(t)
	nobody, _ := tn.user("nobody", tn.role("None"), "")
	for _, r := range router.Routes() {
		if r.Permission != "" {
			path := strings.NewReplacer("{company}", tn.company, "{id}", tn.memberID, "{plugin}", "base").Replace(r.Path)
			nobody.wantError(403, "forbidden", r.Method, path, nil)
		}
	}
}

func TestCompanyAndBranchCRUD(t *testing.T) {
	tn := newTenant(t)
	co := tn.call(201, "POST", "/v1/companies", obj{"code": " abc ", "name": "ABC"})
	if co["code"] != "ABC" || co["base_currency"] != "IDR" || co["active"] != true {
		t.Fatalf("defaults or normalization wrong: %v", co)
	}
	path := "/v1/companies/" + co["id"].(string)
	tn.wantError(409, "duplicate", "POST", "/v1/companies", obj{"code": "ABC", "name": "Again"})
	tn.wantError(422, "invalid", "POST", "/v1/companies", obj{"code": "", "name": "X"})
	tn.wantError(400, "bad_request", "POST", "/v1/companies", obj{"code": "X", "name": "X", "tenant_id": tn.id})
	tn.wantError(422, "invalid", "PATCH", path, obj{"base_currency": "USD"})
	if got := tn.call(200, "PATCH", path, obj{"name": "New"}); got["name"] != "New" || got["code"] != "ABC" {
		t.Fatalf("patch changed the wrong fields: %v", got)
	}

	br := tn.call(201, "POST", path+"/branches", obj{"code": "jkt", "name": "Jakarta"})
	item := path + "/branches/" + br["id"].(string)
	tn.call(200, "GET", item, nil)
	tn.wantError(404, "not_found", "GET", "/v1/companies/"+tn.company+"/branches/"+br["id"].(string), nil)
	tn.wantError(409, "in_use", "DELETE", path, nil)

	tn.call(200, "PATCH", path, obj{"active": false})
	tn.wantError(409, "company_inactive", "PATCH", item, obj{"name": "X"})
	tn.call(200, "GET", item, nil)
	tn.call(200, "PATCH", path, obj{"active": true})

	tn.call(204, "DELETE", item, nil)
	tn.wantError(404, "not_found", "GET", item, nil)
	tn.call(204, "DELETE", path, nil)
	tn.wantError(404, "not_found", "GET", path, nil)
}

func TestListPagesSearchesAndFilters(t *testing.T) {
	tn := newTenant(t)
	path := "/v1/companies/" + tn.company + "/branches"
	for _, code := range []string{"A1", "A2", "B%"} {
		tn.call(201, "POST", path, obj{"code": code, "name": code, "active": code != "A2"})
	}
	for query, want := range map[string][2]int{ // rows, total
		"": {3, 3}, "?limit=2": {2, 3}, "?limit=2&offset=2": {1, 3}, "?q=a": {2, 2}, "?q=%25": {1, 1}, "?active=false": {1, 1},
	} {
		out := tn.call(200, "GET", path+query, nil)
		if len(out["data"].([]any)) != want[0] || int(out["total"].(float64)) != want[1] {
			t.Errorf("%q: want %v, got %v", query, want, out)
		}
	}
	tn.wantError(400, "bad_request", "GET", path+"?limit=x", nil)
}

func TestTenantsAreIsolated(t *testing.T) {
	a, b := newTenant(t), newTenant(t)
	for _, path := range []string{"/v1/companies/" + b.company, "/v1/members/" + b.memberID, "/v1/roles/" + b.roleID("Viewer")} {
		a.wantError(404, "not_found", "GET", path, nil)
		a.wantError(404, "not_found", "PATCH", path, obj{})
		if !strings.Contains(path, "/members/") { // members cannot be deleted
			a.wantError(404, "not_found", "DELETE", path, nil)
		}
	}
	a.wantError(404, "not_found", "PUT", "/v1/members/"+a.memberID+"/roles", assign(b.roleID("Owner"), ""))
	a.wantError(404, "not_found", "POST", "/v1/invitations", invitation("x@example.com", b.roleID("Viewer"), ""))
	a.wantError(422, "invalid_reference", "POST", "/v1/invitations", invitation("x@example.com", a.roleID("Viewer"), b.company))
	client{t, a.token, b.id}.wantError(403, "not_a_member", "GET", "/v1/access", nil)
	client{t, a.token, ""}.wantError(400, "tenant_required", "GET", "/v1/access", nil)
}

func TestRoleInOneCompanyStaysThere(t *testing.T) {
	tn := newTenant(t)
	other := tn.call(201, "POST", "/v1/companies", obj{"code": "OTHER", "name": "Other"})["id"].(string)
	c, _ := tn.user("manager", tn.roleID("Administrator"), tn.company)
	c.call(201, "POST", "/v1/companies/"+tn.company+"/branches", obj{"code": "X", "name": "X"})
	c.wantError(403, "forbidden", "GET", "/v1/companies/"+other, nil)
	c.wantError(403, "forbidden", "POST", "/v1/companies", obj{"code": "Z", "name": "Z"})
	c.wantError(403, "forbidden", "GET", "/v1/members", nil)
	if out := c.call(200, "GET", "/v1/companies", nil); out["total"] != 1.0 {
		t.Fatalf("sees other companies: %v", out)
	}
}

func TestNobodyCanEscalate(t *testing.T) {
	tn := newTenant(t)
	admin, adminID := tn.user("admin", tn.roleID("Administrator"), "")
	ownerRole := tn.roleID("Owner")
	admin.wantError(403, "forbidden", "PUT", "/v1/members/"+adminID+"/roles", assign(ownerRole, ""))
	admin.wantError(403, "forbidden", "POST", "/v1/invitations", invitation("x@example.com", ownerRole, ""))
	admin.wantError(403, "forbidden", "PATCH", "/v1/members/"+tn.memberID, obj{"active": false})
	admin.wantError(403, "forbidden", "PUT", "/v1/members/"+tn.memberID+"/roles", obj{"data": []obj{}})

	big := tn.role("Big custom", "company.delete")
	limited, limitedID := tn.user("limited", tn.role("Role editor",
		"role.read", "role.create", "role.update", "role.delete", "member.assign_roles", "invitation.create"), "")
	limited.wantError(403, "forbidden", "POST", "/v1/roles", obj{"name": "Refused", "permissions": []string{"company.delete"}})
	limited.wantError(403, "forbidden", "PATCH", "/v1/roles/"+big, obj{"permissions": []string{}})
	for _, role := range []string{"Administrator", "Viewer", "Big custom"} {
		limited.wantError(403, "forbidden", "PUT", "/v1/members/"+limitedID+"/roles", assign(tn.roleID(role), ""))
		limited.wantError(403, "forbidden", "POST", "/v1/invitations", invitation("x@example.com", tn.roleID(role), ""))
	}
	if out := tn.call(200, "GET", "/v1/roles?q=Refused", nil); out["total"] != 0.0 {
		t.Fatal("a refused role was saved")
	}
}

func TestRoleRules(t *testing.T) {
	tn := newTenant(t)
	for _, name := range []string{"Owner", "Administrator", "Viewer"} {
		tn.wantError(409, "builtin_role", "PATCH", "/v1/roles/"+tn.roleID(name), obj{"name": "X"})
		tn.wantError(409, "builtin_role", "DELETE", "/v1/roles/"+tn.roleID(name), nil)
	}
	tn.wantError(422, "invalid", "POST", "/v1/roles", obj{"name": "X", "permissions": []string{"no.such"}})
	id := tn.role("Clerk", "branch.read")
	tn.user("clerk", id, "")
	tn.wantError(409, "in_use", "DELETE", "/v1/roles/"+id, nil)
	tn.call(204, "DELETE", "/v1/roles/"+tn.role("Unused"), nil)
	tn.wantError(409, "owner_scope", "PUT", "/v1/members/"+tn.memberID+"/roles", assign(tn.roleID("Owner"), tn.company))
	if perms := tn.call(200, "GET", "/v1/permissions", nil)["data"].([]any); !slices.Contains(perms, any("branch.create")) {
		t.Fatalf("permission list incomplete: %v", perms)
	}
}

// The permission of a plugin added after the roles exist must reach them without any update.
func TestBuiltInRolesIncludeNewModules(t *testing.T) {
	tn := newTenant(t)
	for role, want := range map[string][2]bool{"Administrator": {true, true}, "Viewer": {true, false}} {
		c, _ := tn.user("x", tn.roleID(role), "")
		perms := c.call(200, "GET", "/v1/access", nil)["grants"].([]any)[0].(obj)["permissions"].([]any)
		if slices.Contains(perms, any("base.read")) != want[0] || slices.Contains(perms, any("company.create")) != want[1] {
			t.Errorf("%s has %v", role, perms)
		}
	}
}

func TestTenantKeepsAnOwner(t *testing.T) {
	tn := newTenant(t)
	self := "/v1/members/" + tn.memberID
	tn.wantError(409, "last_owner", "PATCH", self, obj{"active": false})
	tn.wantError(409, "last_owner", "PUT", self+"/roles", obj{"data": []obj{}})
	tn.user("second", tn.roleID("Owner"), "")
	tn.call(200, "PUT", self+"/roles", obj{"data": []obj{}})
}

func TestOneAccountInSeveralTenants(t *testing.T) {
	a, b := newTenant(t), newTenant(t)
	// The owner of a becomes a viewer in b. Their password must not change.
	b.call(201, "POST", "/v1/invitations", invitation(a.ownerEmail, b.roleID("Viewer"), ""))
	client{t: t}.call(200, "POST", "/v1/auth/accept-invitation",
		obj{"token": mailToken(t, a.ownerEmail), "name": "Hijack", "password": "some other password"})
	login(t, a.ownerEmail, "")

	inB := client{t, a.token, b.id} // no new login needed
	if out := inB.call(200, "GET", "/v1/me/tenants", nil); len(out["data"].([]any)) != 2 {
		t.Fatalf("want two tenants: %v", out)
	}
	if out := inB.call(200, "GET", "/v1/me", nil); out["name"] != "Owner" {
		t.Fatalf("the invitation changed the account: %v", out)
	}
	a.call(201, "POST", "/v1/companies", obj{"code": "X", "name": "X"})
	inB.wantError(403, "forbidden", "POST", "/v1/companies", obj{"code": "X", "name": "X"})
	if out := inB.call(200, "GET", "/v1/companies", nil); out["total"] != 1.0 {
		t.Fatalf("sees companies of another tenant: %v", out)
	}
	if out := b.call(200, "GET", "/v1/members", nil); out["total"] != 2.0 {
		t.Fatalf("b should have two members: %v", out)
	}
	if out := a.call(200, "GET", "/v1/members", nil); out["total"] != 1.0 {
		t.Fatalf("a should have one member: %v", out)
	}

	member := "/v1/members/" + inB.call(200, "GET", "/v1/access", nil)["member_id"].(string)
	b.call(200, "PATCH", member, obj{"active": false})
	inB.wantError(403, "not_a_member", "GET", "/v1/access", nil)
	a.call(200, "GET", "/v1/access", nil)
	b.wantError(409, "already_member", "POST", "/v1/invitations", invitation(a.ownerEmail, b.roleID("Viewer"), ""))
}

func TestInvitations(t *testing.T) {
	tn := newTenant(t)
	anyone := client{t: t}
	email := "invited-by-" + tn.slug + "@example.com"
	viewer := tn.roleID("Viewer")
	accept := func(token string) obj { return obj{"token": token, "name": "Budi", "password": password} }

	tn.wantError(422, "invalid", "POST", "/v1/invitations", invitation("not an email", viewer, ""))
	tn.call(201, "POST", "/v1/invitations", invitation(email, viewer, ""))
	first := mailToken(t, email)
	inv := tn.call(201, "POST", "/v1/invitations", invitation(email, viewer, "")) // send again
	second := mailToken(t, email)
	anyone.wantError(400, "invalid_token", "POST", "/v1/auth/accept-invitation", accept(first))

	tn.call(204, "DELETE", "/v1/invitations/"+inv["id"].(string), nil)
	anyone.wantError(400, "invalid_token", "POST", "/v1/auth/accept-invitation", accept(second))

	tn.call(201, "POST", "/v1/invitations", invitation(email, viewer, tn.company))
	token := mailToken(t, email)
	fields := anyone.call(422, "POST", "/v1/auth/accept-invitation", obj{"token": token})["error"].(obj)["fields"].(obj)
	if fields["name"] == nil || fields["password"] == nil {
		t.Fatalf("a new person needs a name and a password: %v", fields)
	}
	anyone.call(200, "POST", "/v1/auth/accept-invitation", accept(token)) // the failed try did not use it up
	anyone.wantError(400, "invalid_token", "POST", "/v1/auth/accept-invitation", accept(token))
	login(t, email, tn.id).call(200, "GET", "/v1/companies/"+tn.company, nil)
}

func TestPasswordsAndSessions(t *testing.T) {
	tn := newTenant(t)
	anyone := client{t: t}
	email := tn.ownerEmail
	creds := obj{"email": email, "password": password}

	tn.wantError(422, "invalid", "PUT", "/v1/me/password", obj{"current_password": "wrong", "new_password": "another password"})
	second := login(t, email, tn.id)
	second.call(204, "PUT", "/v1/me/password", obj{"current_password": password, "new_password": password})
	second.call(200, "GET", "/v1/me", nil)
	tn.wantError(401, "unauthorized", "GET", "/v1/me", nil) // other sessions ended
	second.call(204, "POST", "/v1/auth/logout", nil)
	second.wantError(401, "unauthorized", "GET", "/v1/me", nil)

	for range 5 {
		anyone.wantError(401, "unauthorized", "POST", "/v1/auth/login", obj{"email": email, "password": "wrong"})
	}
	anyone.wantError(401, "unauthorized", "POST", "/v1/auth/login", creds) // locked

	anyone.call(204, "POST", "/v1/auth/forgot-password", obj{"email": "nobody@example.com"}) // same answer, no mail
	anyone.call(204, "POST", "/v1/auth/forgot-password", obj{"email": email})
	token := mailToken(t, email)
	anyone.call(204, "POST", "/v1/auth/forgot-password", obj{"email": email}) // within a minute: no second mail
	accountID, _, _ := strings.Cut(token, ".")
	anyone.wantError(400, "invalid_token", "POST", "/v1/auth/reset-password", obj{"token": accountID + ".guess", "password": password})
	anyone.call(204, "POST", "/v1/auth/reset-password", obj{"token": token, "password": password})
	anyone.wantError(400, "invalid_token", "POST", "/v1/auth/reset-password", obj{"token": token, "password": password})
	login(t, email, tn.id) // a reset unlocks
	if len(mails) != 0 {
		t.Fatalf("unexpected mail: %+v", <-mails)
	}
}

func TestExpiredTokensAreRefused(t *testing.T) {
	tn := newTenant(t)
	anyone := client{t: t}
	tn.call(201, "POST", "/v1/invitations", invitation("late-"+tn.ownerEmail, tn.roleID("Viewer"), ""))
	invite := mailToken(t, "late-"+tn.ownerEmail)
	anyone.call(204, "POST", "/v1/auth/forgot-password", obj{"email": tn.ownerEmail})
	reset := mailToken(t, tn.ownerEmail)
	accountID, _, _ := strings.Cut(reset, ".")
	expire := func(in db.Context, id, table string) {
		err := db.With(context.Background(), owner, in, id, func(tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), `UPDATE `+table+` SET expires_at = now() - interval '1 second'`)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	expire(db.Tenant, tn.id, "invitations")
	expire(db.Account, accountID, "password_resets")
	expire(db.Account, accountID, "sessions")
	anyone.wantError(400, "invalid_token", "POST", "/v1/auth/accept-invitation", obj{"token": invite, "name": "X", "password": password})
	anyone.wantError(400, "invalid_token", "POST", "/v1/auth/reset-password", obj{"token": reset, "password": password})
	tn.wantError(401, "unauthorized", "GET", "/v1/me", nil)
}

func TestLoginIsRateLimitedPerAddress(t *testing.T) {
	limited := server.New(config(2))
	status := func(addr string) int {
		req := httptest.NewRequest("POST", "/v1/auth/login", strings.NewReader(`{"email":"a@example.com","password":"x"}`))
		req.RemoteAddr = addr
		w := httptest.NewRecorder()
		limited.ServeHTTP(w, req)
		return w.Code
	}
	for i, want := range []int{401, 401, 429} {
		if got := status("192.0.2.1:1234"); got != want {
			t.Fatalf("request %d: want %d, got %d", i+1, want, got)
		}
	}
	if got := status("192.0.2.2:1234"); got != 401 {
		t.Fatalf("another address was limited too: %d", got)
	}
}

func TestTenantProfileAndSuspension(t *testing.T) {
	tn := newTenant(t)
	if out := tn.call(200, "PATCH", "/v1/tenant", obj{"name": " Renamed "}); out["name"] != "Renamed" || out["slug"] != tn.slug {
		t.Fatalf("wrong profile: %v", out)
	}
	tn.wantError(400, "bad_request", "PATCH", "/v1/tenant", obj{"slug": "other"})
	if err := platform.SetTenantActive(t.Context(), owner, tn.slug, false); err != nil {
		t.Fatal(err)
	}
	tn.wantError(403, "tenant_suspended", "GET", "/v1/tenant", nil)
	if err := platform.SetTenantActive(t.Context(), owner, tn.slug, true); err != nil {
		t.Fatal(err)
	}
	tn.call(200, "GET", "/v1/tenant", nil)
}

func TestPlugins(t *testing.T) {
	tn := newTenant(t)
	path := "/v1/companies/" + tn.company
	other := tn.call(201, "POST", "/v1/companies", obj{"code": "OTHER", "name": "Other"})["id"].(string)
	tn.wantError(403, "plugin_disabled", "GET", path+"/base", nil)
	tn.wantError(403, "forbidden", "PUT", path+"/plugins/base", nil) // not bought
	tn.wantError(404, "not_found", "PUT", path+"/plugins/nope", nil)

	for _, key := range []string{"base", "extra"} {
		if err := platform.GrantPlugin(t.Context(), owner, fakePlugins, tn.slug, key); err != nil {
			t.Fatal(err)
		}
	}
	if platform.GrantPlugin(t.Context(), owner, fakePlugins, tn.slug, "nope") == nil {
		t.Fatal("granted an unknown plugin")
	}
	tn.wantError(409, "plugin_required", "PUT", path+"/plugins/extra", nil)
	tn.call(200, "PUT", path+"/plugins/base", nil)
	tn.call(200, "PUT", path+"/plugins/extra", nil)
	tn.call(200, "GET", path+"/base", nil)
	tn.wantError(403, "plugin_disabled", "GET", "/v1/companies/"+other+"/base", nil)
	tn.wantError(409, "plugin_required", "DELETE", path+"/plugins/base", nil)
	tn.call(200, "DELETE", path+"/plugins/extra", nil)
	tn.call(200, "DELETE", path+"/plugins/base", nil)
	tn.wantError(403, "plugin_disabled", "GET", path+"/base", nil)

	tn.call(200, "PUT", path+"/plugins/base", nil)
	if platform.RevokePlugin(t.Context(), owner, fakePlugins, tn.slug, "base") == nil {
		t.Fatal("revoked a plugin that extra needs")
	}
	for _, key := range []string{"extra", "base"} {
		if err := platform.RevokePlugin(t.Context(), owner, fakePlugins, tn.slug, key); err != nil {
			t.Fatal(err)
		}
	}
	tn.wantError(403, "plugin_disabled", "GET", path+"/base", nil)
}

func TestAuditLog(t *testing.T) {
	tn := newTenant(t)
	tn.call(200, "PATCH", "/v1/companies/"+tn.company, obj{"name": "Renamed"})
	tn.user("siti", tn.roleID("Viewer"), "")
	out := tn.call(200, "GET", "/v1/audit-log?entity=company", nil)
	entry := out["data"].([]any)[0].(obj)
	if entry["action"] != "update" || entry["before"].(obj)["name"] != "Tenant" || entry["after"].(obj)["name"] != "Renamed" {
		t.Fatalf("wrong audit entry: %v", entry)
	}
	all, _ := json.Marshal(tn.call(200, "GET", "/v1/audit-log", nil))
	if strings.Contains(string(all), "argon2") || strings.Contains(string(all), "token") {
		t.Fatal("the audit log contains a secret")
	}
}

func TestUnclearRoutesPanic(t *testing.T) {
	for _, r := range []api.Route{
		{Method: "GET", Path: "/a"},
		{Method: "GET", Path: "/b/{company}", Permission: "x.read"},
		{Method: "GET", Path: "/v1/sites/{domain}/x", Scope: api.Site}, // not from a plugin
		{Method: "POST", Path: "/d", Scope: api.Account, NeedsKey: true},
		{Method: "GET", Path: "/e", Scope: api.Account, NeedsMFA: true},
		{Method: "GET", Path: "/f", Permission: "x.read", CompanyOf: func(*api.Ctx) (string, error) { return "", nil }},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s was accepted", r.Path)
				}
			}()
			api.NewRouter(nil, nil, nil).Handle(r)
		}()
	}
}

func TestUnclearPluginRoutesPanic(t *testing.T) {
	for _, register := range []func(*api.Router){
		func(r *api.Router) { r.Public("GET /x", nil) },
		func(r *api.Router) { r.Handle(api.Route{Method: "GET", Path: "/c", Permission: "x.read"}) },
		func(r *api.Router) { r.Handle(api.Route{Method: "GET", Path: "/d", Scope: api.Member}) },
		func(r *api.Router) {
			r.Handle(api.Route{Method: "POST", Path: "/v1/sites/{domain}/x", Scope: api.Site})
		},
		func(r *api.Router) { // encrypted columns without "sensitive."
			(&crud.Store[salary, salaryInput, *salaryInput]{Entity: "salary"}).Register(r, "/v1/companies/{company}/s", api.Route{Scope: api.Company})
		},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Error("an unclear plugin route was accepted")
				}
			}()
			register(api.NewRouter(nil, nil, nil).ForPlugin("x"))
		}()
	}
}
