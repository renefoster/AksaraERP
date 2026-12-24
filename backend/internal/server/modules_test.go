package server_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"erp/internal/db"
	"erp/internal/ledger"
	"erp/internal/platform"
	"erp/internal/server"
	"erp/internal/shared/api"
	"erp/internal/shared/crud"
	"erp/internal/shared/secret"
)

// Two fake plugins prove the contract. "base" sells, "extra" needs "base" and listens to
// its sales: an entry in the same transaction and a notice later. "extra" also has
// salaries (sensitive) and a public page.
const fakeTables = `
	CREATE TABLE fake_sales (id uuid PRIMARY KEY DEFAULT gen_random_uuid(), tenant_id uuid NOT NULL, company_id uuid NOT NULL, amount int NOT NULL);
	CREATE TABLE fake_entries (LIKE fake_sales INCLUDING ALL);
	CREATE TABLE fake_notices (LIKE fake_sales INCLUDING ALL);
	CREATE TABLE fake_salaries (LIKE fake_sales INCLUDING ALL, account_number bytea, note bytea, updated_at timestamptz NOT NULL DEFAULT now());
	CREATE TABLE fake_pages (id uuid PRIMARY KEY DEFAULT gen_random_uuid(), tenant_id uuid NOT NULL, company_id uuid NOT NULL, title text NOT NULL, published boolean NOT NULL);
	SELECT isolate_company(t::regclass) FROM unnest(ARRAY['fake_sales', 'fake_entries', 'fake_notices', 'fake_salaries', 'fake_pages']) t;
	CREATE POLICY published ON fake_pages FOR SELECT USING (published
		AND tenant_id = nullif(current_setting('app.site', true), '')::uuid
		AND company_id = nullif(current_setting('app.company_id', true), '')::uuid);
	GRANT SELECT, INSERT, UPDATE, DELETE ON fake_sales, fake_entries, fake_notices, fake_salaries, fake_pages TO erp_app;`

type sale struct {
	ID     string `json:"id"`
	Amount int    `json:"amount"`
}

var sold = api.Event[sale]{Name: "base.sold"}

type salary struct {
	ID string `json:"id" db:"id"`
	salaryInput
	UpdatedAt time.Time `json:"updated_at" db:"updated_at"`
}

type salaryInput struct {
	Amount        int          `json:"amount" db:"amount"`
	AccountNumber secret.Text  `json:"account_number" db:"account_number"`
	Note          *secret.Text `json:"note" db:"note"`
}

func (*salaryInput) Validate() error { return nil }

var fakePlugins = append(slices.Clone(server.Plugins), []platform.Plugin{
	{Key: "base", Name: "Base", Register: func(r *api.Router) {
		const path = "/v1/companies/{company}/base"
		r.Handle(api.Route{Method: "GET", Path: path, Permission: "base.read", Scope: api.Company,
			Do: func(*api.Ctx) (any, error) { return "ok", nil }})
		r.Handle(api.Route{Method: "POST", Path: path, Permission: "base.sell", Scope: api.Company, NeedsKey: true, Status: 201,
			Do: func(c *api.Ctx) (any, error) {
				var s sale
				if err := c.Decode(&s); err != nil {
					return nil, err
				}
				if err := c.Tx.QueryRow(c, `INSERT INTO fake_sales (tenant_id, company_id, amount) VALUES ($1, $2, $3) RETURNING id::text`,
					c.User.TenantID, c.CompanyID, s.Amount).Scan(&s.ID); err != nil {
					return nil, err
				}
				return s, sold.Publish(c, s)
			}})
		r.Handle(api.Route{Method: "POST", Path: path + "/invoice", Permission: "base.sell", Scope: api.Company, Status: 201,
			Do: func(c *api.Ctx) (any, error) {
				var in struct {
					ID string `json:"id"`
				}
				if err := c.Decode(&in); err != nil {
					return nil, err
				}
				return ledger.Post(c, ledger.Entry{Date: "2026-03-01", Description: "Sale", Source: "base", SourceID: in.ID, Lines: []ledger.Line{
					{Role: "receivable", Debit: decimal.NewFromInt(111)},
					{Role: "sales", Credit: decimal.NewFromInt(100)},
					{Role: "vat_out", Credit: decimal.NewFromInt(11)},
				}})
			}})
	}},
	{Key: "extra", Name: "Extra", Requires: []string{"base"}, Register: func(r *api.Router) {
		sold.InTx(r, func(c *api.Ctx, s sale) error {
			if _, err := c.Tx.Exec(c, `INSERT INTO fake_entries (tenant_id, company_id, amount) VALUES ($1, $2, $3)`,
				c.User.TenantID, c.CompanyID, s.Amount); err != nil {
				return err
			}
			if s.Amount < 0 {
				return api.Conflict("period_closed", "refused by the listener")
			}
			return nil
		})
		sold.Later(r, func(c *api.Ctx, s sale) error {
			if _, err := c.Tx.Exec(c, `INSERT INTO fake_notices (tenant_id, company_id, amount) VALUES ($1, $2, $3)`,
				c.User.TenantID, c.CompanyID, s.Amount); err != nil {
				return err
			}
			switch {
			case s.Amount == 13 && !allow13:
				return errors.New("not now")
			case s.Amount == 14:
				panic("broken listener")
			}
			return c.Audit("notify", "notice", s.ID, nil, nil)
		})
		salaries := &crud.Store[salary, salaryInput, *salaryInput]{Entity: "sensitive.salary", Table: "fake_salaries", Order: "amount"}
		salaries.Register(r, "/v1/companies/{company}/salaries", api.Route{Scope: api.Company})
		r.Handle(api.Route{Method: "GET", Path: "/v1/sites/{domain}/pages", Scope: api.Site, Do: func(c *api.Ctx) (any, error) {
			rows, err := c.Tx.Query(c, `SELECT title FROM fake_pages ORDER BY title`) // no filter: the database must do it
			if err != nil {
				return nil, err
			}
			titles, err := pgx.CollectRows(rows, pgx.RowTo[string])
			return obj{"data": titles}, err
		}})
		r.Handle(api.Route{Method: "GET", Path: "/v1/sites/{domain}/leak", Scope: api.Site, Do: func(c *api.Ctx) (any, error) {
			var n int
			err := c.Tx.QueryRow(c, `SELECT (SELECT count(*) FROM fake_salaries) + (SELECT count(*) FROM members) + (SELECT count(*) FROM accounts)`).Scan(&n)
			return obj{"rows": n}, err
		}})
	}},
}...)

var allow13 bool

func (tn tenant) enable(company string, plugins ...string) {
	tn.t.Helper()
	for _, key := range plugins {
		if err := platform.GrantPlugin(tn.t.Context(), owner, fakePlugins, tn.slug, key); err != nil {
			tn.t.Fatal(err)
		}
		tn.call(200, "PUT", "/v1/companies/"+company+"/plugins/"+key, nil)
	}
}

func (tn tenant) exec(company, sql string, args ...any) {
	tn.t.Helper()
	err := db.With(tn.t.Context(), owner, db.Tenant, tn.id, func(tx pgx.Tx) error {
		if err := db.EnterCompany(tn.t.Context(), tx, company); err != nil {
			return err
		}
		_, err := tx.Exec(tn.t.Context(), sql, args...)
		return err
	})
	if err != nil {
		tn.t.Fatal(err)
	}
}

func (tn tenant) wantRows(table string, want int) {
	tn.t.Helper()
	var got int
	err := db.With(tn.t.Context(), owner, db.Tenant, tn.id, func(tx pgx.Tx) error {
		if err := db.EnterCompany(tn.t.Context(), tx, tn.company); err != nil {
			return err
		}
		return tx.QueryRow(tn.t.Context(), `SELECT count(*) FROM `+table).Scan(&got)
	})
	if err != nil || got != want {
		tn.t.Fatalf("%s: want %d rows, got %d (%v)", table, want, got, err)
	}
}

// deliver empties the event queue, as the worker does.
func deliver(t *testing.T) {
	t.Helper()
	for {
		found, err := router.Deliver(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !found {
			return
		}
	}
}

func key(k string) map[string]string { return map[string]string{"Idempotency-Key": k} }

func TestModulesShareOneTransaction(t *testing.T) {
	tn := newTenant(t)
	path := "/v1/companies/" + tn.company + "/base"
	tn.enable(tn.company, "base")
	tn.callWith(key("1"), 201, "POST", path, obj{"amount": 5}) // extra is off: no entry, no notice
	tn.wantRows("fake_entries", 0)
	tn.wantRows("event_queue", 0)

	tn.enable(tn.company, "extra")
	tn.callWith(key("2"), 201, "POST", path, obj{"amount": 6})
	tn.wantRows("fake_entries", 1)
	tn.callWith(key("3"), 409, "POST", path, obj{"amount": -1}) // the listener fails after writing
	tn.wantRows("fake_sales", 2)
	tn.wantRows("fake_entries", 1)
	tn.wantRows("event_queue", 1)
	deliver(t)
	tn.wantRows("fake_notices", 1)
	tn.wantRows("event_queue", 0)
	entry := tn.call(200, "GET", "/v1/audit-log?entity=notice", nil)["data"].([]any)[0].(obj)
	if entry["actor"] != "system" || entry["member_id"] != nil {
		t.Fatalf("wrong actor: %v", entry)
	}

	tn.call(200, "DELETE", "/v1/companies/"+tn.company+"/plugins/extra", nil)
	tn.callWith(key("4"), 201, "POST", path, obj{"amount": 7})
	tn.wantRows("fake_entries", 1)
	tn.wantRows("event_queue", 0)
}

func TestSendingAgainNeverPostsTwice(t *testing.T) {
	tn := newTenant(t)
	tn.enable(tn.company, "base", "extra")
	path := "/v1/companies/" + tn.company + "/base"
	tn.wantError(400, "key_required", "POST", path, obj{"amount": 1})

	first := tn.callWith(key("a"), 201, "POST", path, obj{"amount": 1})
	again := tn.callWith(key("a"), 201, "POST", path, obj{"amount": 1})
	if first["id"] != again["id"] {
		t.Fatalf("a different answer: %v, %v", first, again)
	}
	if out := tn.callWith(key("a"), 409, "POST", path, obj{"amount": 2}); out["error"].(obj)["code"] != "key_reused" {
		t.Fatal(out)
	}
	tn.wantRows("fake_sales", 1)
	tn.wantRows("fake_entries", 1)

	tn.callWith(key("b"), 409, "POST", path, obj{"amount": -1}) // a failure does not use up the key
	tn.wantRows("idempotency_keys", 1)

	var wg sync.WaitGroup
	codes := make(chan int, 10)
	for range 10 {
		wg.Go(func() { codes <- tn.send("POST", path, key("c"), obj{"amount": 3}).Code })
	}
	wg.Wait()
	close(codes)
	for code := range codes {
		if code != 201 {
			t.Errorf("concurrent retry: got %d", code)
		}
	}
	tn.wantRows("fake_sales", 2)

	other, _ := tn.user("other", tn.roleID("Administrator"), "")
	other.callWith(key("a"), 201, "POST", path, obj{"amount": 1}) // keys belong to one member
	tn.wantRows("fake_sales", 3)

	// Losing the permission also ends access to saved answers.
	seller, id := tn.user("seller", tn.role("Seller", "base.sell"), "")
	seller.callWith(key("s"), 201, "POST", path, obj{"amount": 1})
	tn.call(200, "PUT", "/v1/members/"+id+"/roles", obj{"data": []obj{}})
	seller.callWith(key("s"), 403, "POST", path, obj{"amount": 1})
	deliver(t)
}

func TestFailedEventsAreRetried(t *testing.T) {
	tn := newTenant(t)
	tn.enable(tn.company, "base", "extra")
	path := "/v1/companies/" + tn.company + "/base"
	due := func() { tn.exec(tn.company, `UPDATE event_queue SET run_at = now() - interval '1 second'`) }
	tn.callWith(key("1"), 201, "POST", path, obj{"amount": 13})
	tn.callWith(key("2"), 201, "POST", path, obj{"amount": 14}) // panics
	tn.callWith(key("3"), 201, "POST", path, obj{"amount": 15})
	deliver(t)
	tn.wantRows("fake_notices", 1) // failures do not block others and leave nothing behind
	tn.wantRows("event_queue WHERE attempts = 1 AND last_error IS NOT NULL AND run_at > now()", 2)
	tn.exec(tn.company, `DELETE FROM event_queue WHERE (payload->>'amount')::int = 14`)

	allow13 = true
	defer func() { allow13 = false }()
	tn.call(200, "DELETE", "/v1/companies/"+tn.company+"/plugins/extra", nil)
	due()
	deliver(t)
	tn.wantRows("event_queue", 1) // waits while the plugin is off
	tn.wantRows("fake_notices", 1)
	tn.call(200, "PUT", "/v1/companies/"+tn.company+"/plugins/extra", nil)
	due()
	deliver(t)
	tn.wantRows("event_queue", 0)
	tn.wantRows("fake_notices", 2)
}

func TestSensitiveDataStaysPrivate(t *testing.T) {
	tn := newTenant(t)
	tn.enable(tn.company, "base", "extra")
	other := tn.call(201, "POST", "/v1/companies", obj{"code": "OTHER", "name": "Other"})["id"].(string)
	tn.enable(other, "base", "extra")
	path := "/v1/companies/" + tn.company + "/salaries"
	tn.wantError(403, "mfa_required", "GET", path, nil)
	tn.enableMFA()
	id := tn.call(201, "POST", path, obj{"amount": 98765431})["id"].(string)
	tn.call(200, "PATCH", path+"/"+id, obj{"amount": 98765432})
	tn.wantError(404, "not_found", "GET", "/v1/companies/"+other+"/salaries/"+id, nil)

	admin, adminID := tn.user("admin", tn.roleID("Administrator"), "")
	viewer, _ := tn.user("viewer", tn.roleID("Viewer"), "")
	for _, c := range []client{admin, viewer} {
		c.wantError(403, "forbidden", "GET", path, nil)
		c.wantError(403, "forbidden", "GET", path+"/"+id, nil)
	}
	admin.wantError(403, "forbidden", "POST", "/v1/roles", obj{"name": "Sneaky", "permissions": []string{"sensitive.salary.read"}})
	log, _ := json.Marshal(viewer.call(200, "GET", "/v1/audit-log", nil))
	if strings.Contains(string(log), "9876543") || !strings.Contains(string(log), `"amount":"[hidden]"`) {
		t.Fatalf("wrong audit log: %s", log)
	}

	payroll := tn.role("Payroll", "sensitive.salary.read")
	admin.wantError(403, "forbidden", "PUT", "/v1/members/"+adminID+"/roles", assign(payroll, ""))
	clerk, _ := tn.user("clerk", payroll, tn.company)
	clerk.wantError(403, "mfa_required", "GET", path, nil)
	clerk.enableMFA()
	clerk.call(200, "GET", path, nil)
	clerk.wantError(403, "forbidden", "GET", "/v1/companies/"+other+"/salaries", nil)
}

// Even a query that forgets every filter stays inside the company.
func TestDatabaseKeepsCompaniesApart(t *testing.T) {
	tn := newTenant(t)
	other := tn.call(201, "POST", "/v1/companies", obj{"code": "OTHER", "name": "Other"})["id"].(string)
	const insert = `INSERT INTO fake_salaries (tenant_id, company_id, amount) VALUES ($1, $2, 1)`
	tn.exec(tn.company, insert, tn.id, tn.company)
	count := func(company string) (n int) {
		err := db.With(t.Context(), app, db.Tenant, tn.id, func(tx pgx.Tx) error {
			if company != "" {
				if err := db.EnterCompany(t.Context(), tx, company); err != nil {
					return err
				}
			}
			return tx.QueryRow(t.Context(), `SELECT count(*) FROM fake_salaries`).Scan(&n)
		})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if a, b, none := count(tn.company), count(other), count(""); a != 1 || b != 0 || none != 0 {
		t.Fatalf("own %d, other %d, no company %d", a, b, none)
	}
	err := db.With(t.Context(), app, db.Tenant, tn.id, func(tx pgx.Tx) error {
		if err := db.EnterCompany(t.Context(), tx, other); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), insert, tn.id, tn.company)
		return err
	})
	if !api.IsDBCode(err, "42501") {
		t.Fatalf("wrote into another company: %v", err)
	}
}

func TestChangesNeedTheLatestVersion(t *testing.T) {
	tn := newTenant(t)
	path := "/v1/companies/" + tn.company
	version := func(v any) map[string]string { return map[string]string{"If-Match": fmt.Sprint(v)} }
	code := func(out obj) any { return out["error"].(obj)["code"] }
	seen := tn.call(200, "GET", path, nil)["updated_at"]
	if out := tn.callWith(nil, 428, "PATCH", path, obj{"name": "A"}); code(out) != "version_required" {
		t.Fatal(out)
	}
	tn.callWith(version("yesterday"), 400, "PATCH", path, obj{"name": "A"})
	next := tn.callWith(version(seen), 200, "PATCH", path, obj{"name": "A"})["updated_at"]
	if out := tn.callWith(version(seen), 409, "PATCH", path, obj{"name": "B"}); code(out) != "changed" {
		t.Fatal(out)
	}
	tn.callWith(version(next), 200, "PATCH", path, obj{"name": "B"})
}

func TestPublicSite(t *testing.T) {
	tn := newTenant(t)
	tn.enable(tn.company, "base", "extra")
	domain := tn.slug + ".example.com"
	tn.exec(tn.company, `INSERT INTO site_domains (domain, tenant_id, company_id) VALUES ($1, $2, $3)`, domain, tn.id, tn.company)
	tn.exec(tn.company, `INSERT INTO fake_pages (tenant_id, company_id, title, published) VALUES ($1, $2, 'Home', true), ($1, $2, 'Draft', false)`, tn.id, tn.company)
	tn.exec(tn.company, `INSERT INTO fake_salaries (tenant_id, company_id, amount) VALUES ($1, $2, 1)`, tn.id, tn.company)
	visitor := client{t: t}
	path := "/v1/sites/" + domain

	for _, p := range []string{path, "/v1/sites/" + strings.ToUpper(domain)} {
		if got := visitor.call(200, "GET", p+"/pages", nil)["data"].([]any); len(got) != 1 || got[0] != "Home" {
			t.Fatalf("a visitor sees %v", got)
		}
	}
	if got := visitor.call(200, "GET", path+"/leak", nil)["rows"]; got != 0.0 {
		t.Fatalf("a visitor can reach %v private rows", got)
	}
	visitor.wantError(404, "not_found", "GET", "/v1/sites/unknown.example.com/pages", nil)

	if err := platform.SetTenantActive(t.Context(), owner, tn.slug, false); err != nil {
		t.Fatal(err)
	}
	visitor.wantError(404, "not_found", "GET", path+"/pages", nil)
	if err := platform.SetTenantActive(t.Context(), owner, tn.slug, true); err != nil {
		t.Fatal(err)
	}
	tn.call(200, "PATCH", "/v1/companies/"+tn.company, obj{"active": false})
	visitor.wantError(404, "not_found", "GET", path+"/pages", nil)
	tn.call(200, "PATCH", "/v1/companies/"+tn.company, obj{"active": true})
	tn.call(200, "DELETE", "/v1/companies/"+tn.company+"/plugins/extra", nil)
	visitor.wantError(404, "not_found", "GET", path+"/pages", nil)

	full := router
	defer func() { router = full }()
	router = server.New(config(1))
	visitor.wantError(404, "not_found", "GET", path+"/pages", nil)
	visitor.wantError(429, "rate_limited", "GET", path+"/pages", nil)
}

// docs/KEY-ROTATION.md: a retry after the data key was replaced gets the saved answer while
// the old key is loaded, and a clean refusal once it is gone; it never runs twice.
func TestSendingAgainAfterTheKeyIsReplaced(t *testing.T) {
	tn := newTenant(t)
	tn.enable(tn.company, "base", "extra")
	path := "/v1/companies/" + tn.company + "/base"
	first := tn.callWith(key("rotate"), 201, "POST", path, obj{"amount": 1})

	dropOld := replaceKey(t)
	again := tn.callWith(key("rotate"), 201, "POST", path, obj{"amount": 1})
	if first["id"] != again["id"] {
		t.Fatalf("a different answer: %v, %v", first, again)
	}
	tn.callWith(key("rotate"), 409, "POST", path, obj{"amount": 2}) // still compared with the old fingerprint

	dropOld()
	if out := tn.callWith(key("rotate"), 409, "POST", path, obj{"amount": 1}); out["error"].(obj)["code"] != "key_expired" {
		t.Fatal(out)
	}
	tn.wantRows("fake_sales", 1)
}
