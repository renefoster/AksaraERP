package server_test

import (
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"erp/internal/db"
	"erp/internal/shared/api"
)

// books is the accounting module of one company.
type books struct {
	tenant
	path     string
	accounts map[string]string // code to id
	keys     int
}

func newBooks(t *testing.T) *books {
	t.Helper()
	b := &books{tenant: newTenant(t), accounts: map[string]string{}}
	b.path = "/v1/companies/" + b.company + "/accounting"
	for _, a := range b.call(200, "GET", b.path+"/accounts?limit=200", nil)["data"].([]any) {
		b.accounts[a.(obj)["code"].(string)] = a.(obj)["id"].(string)
	}
	return b
}

// entry builds a journal from "code amount" pairs; a negative amount is a credit.
func (b *books) entry(date string, lines ...string) obj {
	var out []obj
	for _, l := range lines {
		code, amount, _ := strings.Cut(l, " ")
		side := "debit"
		if strings.HasPrefix(amount, "-") {
			side, amount = "credit", amount[1:]
		}
		out = append(out, obj{"account_id": b.accounts[code], side: amount})
	}
	return obj{"date": date, "description": "Test", "lines": out}
}

func (b *books) send(status int, path string, body any) obj {
	b.t.Helper()
	b.keys++
	return b.callWith(key(fmt.Sprint("books", b.keys)), status, "POST", b.path+path, body)
}

func (b *books) refuse(status int, code, path string, body any) {
	b.t.Helper()
	if got := b.send(status, path, body)["error"].(obj)["code"]; got != code {
		b.t.Fatalf("want %s, got %v", code, got)
	}
}

func TestJournals(t *testing.T) {
	b := newBooks(t)
	j := b.send(201, "/journals", b.entry("2026-01-05", "1111 1000.50", "3101 -1000.50"))
	if j["number"] != "JRN-2026-000001" || j["total"] != "1000.5" || j["date"] != "2026-01-05" || len(j["lines"].([]any)) != 2 {
		t.Fatalf("wrong journal: %v", j)
	}
	out := b.send(422, "/journals", b.entry("2026-01-05", "1111 10", "3101 -9"))
	if out["error"].(obj)["fields"].(obj)["lines"] == nil { // a clear message, not only the database's refusal
		t.Fatal(out)
	}
	b.refuse(422, "invalid", "/journals", b.entry("2026-01-05", "1111 10.001", "3101 -10.001"))
	b.refuse(422, "invalid", "/journals", b.entry("2026-01-05", "1111 1e9999", "3101 -1e9999"))
	b.refuse(422, "invalid", "/journals", b.entry("2026-01-05", "1111 0", "3101 -0"))
	b.refuse(422, "invalid", "/journals", b.entry("2026-01-05", "1111 10"))
	b.refuse(422, "invalid", "/journals", b.entry("2026-02-30", "1111 10", "3101 -10"))
	b.refuse(422, "invalid", "/journals", b.entry("2026-01-05", "1111 10", "nope -10"))
	b.wantError(400, "key_required", "POST", b.path+"/journals", b.entry("2026-01-05", "1111 10", "3101 -10"))

	reverse := "/journals/" + j["id"].(string) + "/reverse"
	b.refuse(422, "invalid", reverse, obj{"date": "2026-01-04"})
	r := b.send(201, reverse, obj{"date": "2026-01-06"})
	if r["number"] != "JRN-2026-000002" || r["reverses"] != j["id"] || r["lines"].([]any)[0].(obj)["credit"] != "1000.5" {
		t.Fatalf("wrong reversal, or a refused journal used a number: %v", r)
	}
	b.refuse(409, "already_reversed", reverse, obj{"date": "2026-01-06"})
	b.refuse(409, "is_reversal", "/journals/"+r["id"].(string)+"/reverse", obj{"date": "2026-01-06"})
	for query, want := range map[string]float64{"": 2, "?from=2026-01-06": 1, "?to=2026-01-04": 0, "?source=manual": 2, "?q=000001": 2} {
		if out := b.call(200, "GET", b.path+"/journals"+query, nil); out["total"] != want {
			t.Errorf("%q: want %v, got %v", query, want, out["total"])
		}
	}

	var wg sync.WaitGroup // numbers stay unique and without gaps
	for i := range 10 {
		wg.Go(func() {
			w := b.tenant.send("POST", b.path+"/journals", key(fmt.Sprint("par", i)), b.entry("2026-01-07", "1111 1", "3101 -1"))
			if w.Code != 201 {
				t.Error(w.Code, w.Body)
			}
		})
	}
	wg.Wait()
	if got := b.send(201, "/journals", b.entry("2026-01-08", "1111 1", "3101 -1"))["number"]; got != "JRN-2026-000013" {
		t.Fatalf("numbers have a gap: %v", got)
	}
}

// The database refuses what a buggy module might try.
func TestDatabaseProtectsTheBooks(t *testing.T) {
	b := newBooks(t)
	other := b.call(201, "POST", "/v1/companies", obj{"code": "OTHER", "name": "Other"})["id"].(string)
	journal := b.send(201, "/journals", b.entry("2026-01-05", "1111 10", "3101 -10"))["id"].(string)
	b.call(200, "POST", b.path+"/close", obj{"until": "2025-12-31"})
	ctx := t.Context()
	try := func(company string, do func(tx pgx.Tx) error) error {
		return db.With(ctx, app, db.Tenant, b.id, func(tx pgx.Tx) error {
			if err := db.EnterCompany(ctx, tx, company); err != nil {
				return err
			}
			return do(tx)
		})
	}
	insert := func(tx pgx.Tx, company, date string) (id string, err error) {
		err = tx.QueryRow(ctx, `INSERT INTO journals (tenant_id, company_id, number, date, description, source, total)
			VALUES ($1, $2, gen_random_uuid()::text, $3::date, 'x', 'x', 5) RETURNING id::text`, b.id, company, date).Scan(&id)
		return id, err
	}
	line := func(tx pgx.Tx, company, journal, code string, debit, credit int) error {
		_, err := tx.Exec(ctx, `INSERT INTO journal_lines (tenant_id, company_id, journal_id, account_id, debit, credit) VALUES ($1, $2, $3, $4, $5, $6)`,
			b.id, company, journal, b.accounts[code], debit, credit)
		return err
	}
	for name, c := range map[string]struct {
		code, company string
		do            func(tx pgx.Tx) error
	}{
		"no lines": {"23514", b.company, func(tx pgx.Tx) error { _, err := insert(tx, b.company, "2026-01-01"); return err }},
		"unbalanced": {"23514", b.company, func(tx pgx.Tx) error {
			id, err := insert(tx, b.company, "2026-01-01")
			if err == nil {
				err = line(tx, b.company, id, "1111", 5, 0)
			}
			if err == nil {
				err = line(tx, b.company, id, "3101", 0, 4)
			}
			return err
		}},
		"lines added to an old journal": {"23514", b.company, func(tx pgx.Tx) error {
			if err := line(tx, b.company, journal, "1111", 5, 0); err != nil {
				return err
			}
			return line(tx, b.company, journal, "3101", 0, 5)
		}},
		"closed period": {"23514", b.company, func(tx pgx.Tx) error { _, err := insert(tx, b.company, "2025-12-31"); return err }},
		"account of another company": {"23503", other, func(tx pgx.Tx) error {
			id, err := insert(tx, other, "2026-01-01")
			if err != nil {
				return err
			}
			return line(tx, other, id, "1111", 5, 0)
		}},
		"change": {"42501", b.company, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, `UPDATE journal_lines SET debit = 1`); return err }},
		"delete": {"42501", b.company, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, `DELETE FROM journals`); return err }},
	} {
		err := try(c.company, c.do)
		if !api.IsDBCode(err, c.code) || name == "closed period" && !strings.Contains(err.Error(), "period is closed") {
			t.Errorf("%s: want SQLSTATE %s, got %v", name, c.code, err)
		}
	}
	b.wantError(409, "in_use", "DELETE", "/v1/companies/"+b.company, nil)
}

func TestClosingThePeriod(t *testing.T) {
	b := newBooks(t)
	old := b.send(201, "/journals", b.entry("2026-01-31", "1111 10", "3101 -10"))["id"].(string)
	b.wantError(422, "invalid", "POST", b.path+"/close", obj{"until": "2999-01-01"})
	tomorrow := time.Now().In(time.FixedZone("WIB", 7*60*60)).AddDate(0, 0, 1).Format(time.DateOnly)
	b.wantError(422, "invalid", "POST", b.path+"/close", obj{"until": tomorrow})
	b.call(200, "POST", b.path+"/close", obj{"until": "2026-01-31"})
	b.refuse(409, "period_closed", "/journals", b.entry("2026-01-31", "1111 10", "3101 -10"))
	b.refuse(409, "period_closed", "/journals/"+old+"/reverse", obj{"date": "2026-01-31"})
	b.send(201, "/journals/"+old+"/reverse", obj{"date": "2026-02-01"})
	b.wantError(409, "period_closed", "POST", b.path+"/close", obj{"until": "2026-01-30"})

	closer, _ := b.user("closer", b.role("Closer", "accounting_period.close"), b.company)
	closer.call(200, "POST", b.path+"/close", obj{"until": "2026-02-28"})
	closer.wantError(403, "forbidden", "POST", b.path+"/reopen", obj{"until": nil})
	b.wantError(422, "invalid", "POST", b.path+"/reopen", obj{"until": "2026-03-31"})
	b.call(200, "POST", b.path+"/reopen", obj{"until": "2026-01-31"})
	b.send(201, "/journals", b.entry("2026-02-01", "1111 10", "3101 -10"))

	// Closing waits for a posting that is still running.
	ctx := t.Context()
	posting, closed := make(chan struct{}), make(chan int, 1)
	err := db.With(ctx, app, db.Tenant, b.id, func(tx pgx.Tx) error {
		if err := db.EnterCompany(ctx, tx, b.company); err != nil {
			return err
		}
		var id string
		if err := tx.QueryRow(ctx, `INSERT INTO journals (tenant_id, company_id, number, date, description, source, total)
			VALUES ($1, $2, 'RACE', '2026-03-01', 'x', 'x', 5) RETURNING id::text`, b.id, b.company).Scan(&id); err != nil {
			return err
		}
		go func() {
			close(posting)
			closed <- b.tenant.send("POST", b.path+"/close", nil, obj{"until": "2026-03-31"}).Code
		}()
		<-posting
		if _, err := tx.Exec(ctx, `SELECT pg_sleep(0.3)`); err != nil {
			return err
		}
		select {
		case code := <-closed:
			closed <- code
			t.Error("closed while a posting was running")
		default:
		}
		_, err := tx.Exec(ctx, `INSERT INTO journal_lines (tenant_id, company_id, journal_id, account_id, debit, credit)
			VALUES ($1, $2, $3, $4, 5, 0), ($1, $2, $3, $5, 0, 5)`, b.id, b.company, id, b.accounts["1111"], b.accounts["3101"])
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if code := <-closed; code != 200 {
		t.Fatalf("close: %d", code)
	}
}

func TestAccountsAndRoles(t *testing.T) {
	b := newBooks(t)
	path := b.path + "/accounts"
	b.wantError(422, "invalid", "POST", path, obj{"code": "X", "name": "X", "category": "nope"})
	bca := b.call(201, "POST", path, obj{"code": "1125", "name": "Piutang Toko", "category": "current_asset"})["id"].(string)
	b.wantError(422, "invalid", "PATCH", path+"/"+bca, obj{"category": "equity"})
	b.wantError(409, "in_use", "DELETE", path+"/"+b.accounts["1121"], nil)
	role := b.path + "/roles/receivable"
	b.wantError(409, "wrong_category", "PUT", role, obj{"account_id": b.accounts["2211"]})
	b.wantError(409, "has_role", "PUT", role, obj{"account_id": b.accounts["1111"]})
	b.wantError(404, "not_found", "PUT", b.path+"/roles/nope", obj{"account_id": bca})
	if out := b.call(200, "PUT", role, obj{"account_id": bca}); out["role"] != "receivable" {
		t.Fatal(out)
	}
	b.call(204, "DELETE", path+"/"+b.accounts["1121"], nil)

	// Headings group accounts of one category, to any depth.
	b.refuse(422, "invalid", "/journals", b.entry("2026-01-01", "1110 1", "3101 -1"))
	b.wantError(422, "invalid", "PATCH", path+"/"+b.accounts["1111"], obj{"parent_id": b.accounts["1113"]})           // not a heading
	b.wantError(422, "invalid_reference", "PATCH", path+"/"+b.accounts["1111"], obj{"parent_id": b.accounts["2110"]}) // another category
	sub := b.call(201, "POST", path, obj{"code": "1119", "name": "Kas Toko", "category": "current_asset", "heading": true, "parent_id": b.accounts["1110"]})["id"].(string)
	if out := b.call(422, "PATCH", path+"/"+b.accounts["1110"], obj{"parent_id": sub}); !strings.Contains(fmt.Sprint(out), "under itself") {
		t.Fatal(out)
	}
	b.wantError(409, "in_use", "DELETE", path+"/"+b.accounts["1110"], nil)
	b.call(200, "PATCH", path+"/"+b.accounts["1111"], obj{"parent_id": sub})
	b.send(201, "/journals", b.entry("2025-01-01", "1111 7", "1113 3", "3101 -10"))
	sheet := b.call(200, "GET", b.path+"/reports/balance-sheet?date=2025-01-01", nil)["sections"].([]any)[0].(obj)
	var tree []string
	for _, row := range sheet["data"].([]any) {
		tree = append(tree, fmt.Sprint(row.(obj)["level"], row.(obj)["code"], "=", row.(obj)["amount"]))
	}
	if got := strings.Join(tree, " "); got != "01110=10 11113=3 11119=7 21111=7" {
		t.Fatalf("wrong tree: %s", got)
	}
	if sheet["total"] != "10" {
		t.Fatalf("headings are counted twice: %v", sheet["total"])
	}

	b.call(200, "PATCH", path+"/"+b.accounts["1151"], obj{"active": false})
	b.refuse(422, "invalid", "/journals", b.entry("2026-01-01", "1151 1", "3101 -1"))
	b.send(201, "/journals", b.entry("2026-01-01", "1123 1", "3101 -1"))
	b.wantError(409, "in_use", "DELETE", path+"/"+b.accounts["1123"], nil)
}

// Other modules post through the engine, also while Accounting is switched off.
func TestModulesPostJournals(t *testing.T) {
	b := newBooks(t)
	b.enable(b.company, "base")
	plugin := "/v1/companies/" + b.company + "/plugins/accounting"
	b.call(200, "DELETE", plugin, nil)
	b.wantError(403, "plugin_disabled", "GET", b.path+"/journals", nil)
	sell := "/v1/companies/" + b.company + "/base/invoice"
	doc := obj{"id": b.memberID} // any id
	posted := b.call(201, "POST", sell, doc)
	b.wantError(409, "duplicate", "POST", sell, doc)
	b.call(200, "PUT", plugin, nil)
	if out := b.call(200, "GET", b.path+"/journals?source=base", nil); out["total"] != 1.0 {
		t.Fatalf("history is missing: %v", out)
	}
	b.refuse(409, "other_source", "/journals/"+posted["id"].(string)+"/reverse", obj{"date": "2026-03-01"})
}

func TestReports(t *testing.T) {
	b := newBooks(t)
	for _, j := range []obj{
		b.entry("2025-06-01", "1113 1000", "3101 -1000"),                                // capital
		b.entry("2025-12-31", "1113 300", "4101 -300"),                                  // sales last year
		b.entry("2026-01-10", "1121 1110", "4101 -1000", "2121 -110"),                   // sale with VAT
		b.entry("2026-01-11", "5101 400.25", "1113 -400.25"),                            // cost
		b.entry("2026-01-12", "6301 100", "8301 5", "9101 20", "8101 -15", "1113 -110"), // the rest
		b.entry("2026-02-01", "1113 1110", "1121 -1110"),                                // paid later
	} {
		b.send(201, "/journals", j)
	}
	get := func(report string) obj { b.t.Helper(); return b.call(200, "GET", b.path+"/reports/"+report, nil) }
	check := func(name string, got obj, want map[string]string) {
		t.Helper()
		for field, value := range want {
			if got[field] != value {
				t.Errorf("%s: %s: want %s, got %v", name, field, value, got[field])
			}
		}
	}
	check("profit", get("profit-loss?from=2026-01-01&to=2026-01-31"), map[string]string{
		"gross_profit": "599.75", "operating_profit": "499.75", "profit_before_financing_and_tax": "514.75", "profit_before_tax": "509.75", "net_profit": "489.75"})
	sheet := get("balance-sheet?date=2026-01-31")
	check("balance sheet", sheet, map[string]string{"fiscal_year_start": "2026-01-01", "earlier_profit": "300", "current_profit": "489.75",
		"total_assets": "1899.75", "total_liabilities": "110", "total_equity": "1789.75"})
	b.call(200, "PATCH", b.path+"/settings", obj{"fiscal_start_month": 4})
	check("fiscal year from April", get("balance-sheet?date=2026-01-31"), map[string]string{
		"fiscal_year_start": "2025-04-01", "earlier_profit": "0", "current_profit": "789.75", "total_equity": "1789.75"})

	trial := get("trial-balance?from=2026-01-01&to=2026-01-31")
	check("trial balance", trial, map[string]string{"total_debit": "1635.25", "total_credit": "1635.25"})
	check("bank", trial["data"].([]any)[0].(obj), map[string]string{"code": "1113", "opening": "1300", "debit": "0", "credit": "510.25", "closing": "789.75"})

	bank := get("general-ledger?from=2026-01-01&to=2026-12-31&limit=1&offset=1&account_id=" + b.accounts["1113"])
	check("general ledger", bank, map[string]string{"opening": "1300", "closing": "1899.75"})
	check("second line", bank["data"].([]any)[0].(obj), map[string]string{"date": "2026-01-12", "balance": "789.75"})
	b.wantError(400, "bad_request", "GET", b.path+"/reports/balance-sheet", nil)
	b.wantError(400, "bad_request", "GET", b.path+"/reports/profit-loss?from=2026-02-01&to=2026-01-01", nil)

	viewer, _ := b.user("viewer", b.roleID("Viewer"), "")
	viewer.call(200, "GET", b.path+"/reports/balance-sheet?date=2026-01-31", nil)
	viewer.wantError(403, "forbidden", "POST", b.path+"/journals", nil)
}

func TestCashFlowAndEquity(t *testing.T) {
	b := newBooks(t)
	for _, j := range []obj{
		b.entry("2025-12-01", "1113 1000", "3101 -1000"),
		b.entry("2025-12-02", "1113 50", "4101 -50"),
		b.entry("2026-01-01", "1113 500", "2211 -500"),                        // loan
		b.entry("2026-01-02", "1213 300", "1113 -300"),                        // buy a vehicle
		b.entry("2026-01-31", "6401 30", "1219 -30"),                          // depreciation, no cash
		b.entry("2026-02-01", "1121 200", "4101 -200"),                        // not paid yet
		b.entry("2026-02-02", "8301 5", "1113 -5"),                            // interest
		b.entry("2026-02-03", "1113 320", "1219 30", "1213 -300", "7101 -50"), // sell the vehicle
		b.entry("2026-02-04", "3104 40", "1113 -40"),                          // dividend
		b.entry("2026-02-05", "1212 70", "3201 -70"),                          // revaluation, no cash
	} {
		b.send(201, "/journals", j)
	}
	out := b.call(200, "GET", b.path+"/reports/cash-flow?from=2026-01-01&to=2026-12-31", nil)
	total := func(name string) any { return out[name].(obj)["total"] }
	for name, want := range map[string][2]any{
		"net profit": {out["net_profit"], "215"}, "opening": {out["opening_cash"], "1050"}, "closing": {out["closing_cash"], "1525"},
		"operating": {total("operating"), "-5"}, "investing": {total("investing"), "20"}, "financing": {total("financing"), "460"},
	} {
		if want[0] != want[1] {
			t.Errorf("%s: want %v, got %v", name, want[1], want[0])
		}
	}

	equity := b.call(200, "GET", b.path+"/reports/equity-changes?from=2026-01-01&to=2026-12-31", nil)
	sheet := b.call(200, "GET", b.path+"/reports/balance-sheet?date=2026-12-31", nil)
	if p, all := equity["profit"].(obj), equity["total"].(obj); p["opening"] != "50" || p["change"] != "215" ||
		all["opening"] != "1050" || all["closing"] != "1295" || sheet["total_equity"] != "1295" {
		t.Errorf("wrong equity: %v, balance sheet %v", equity, sheet["total_equity"])
	}
	profit := b.call(200, "GET", b.path+"/reports/profit-loss?from=2026-01-01&to=2026-12-31", nil)
	if profit["net_profit"] != "215" || profit["comprehensive_income"] != "285" {
		t.Errorf("wrong comprehensive income: %v", profit)
	}
	// A new bank account counts as cash through its heading, also through a heading in between.
	group := b.call(201, "POST", b.path+"/accounts", obj{"code": "1118", "name": "Bank Lain", "category": "current_asset", "heading": true, "parent_id": b.accounts["1110"]})["id"]
	b.accounts["1119"] = b.call(201, "POST", b.path+"/accounts", obj{"code": "1119", "name": "Bank B", "category": "current_asset", "parent_id": group})["id"].(string)
	b.send(201, "/journals", b.entry("2027-01-01", "1119 100", "1113 -100"))
	moved := b.call(200, "GET", b.path+"/reports/cash-flow?from=2027-01-01&to=2027-01-31", nil)
	if moved["change"] != "0" || moved["operating"].(obj)["total"] != "0" || moved["closing_cash"] != "1525" {
		t.Errorf("a transfer between banks changed the cash flow: %v", moved)
	}
	// A company may present interest paid under financing instead.
	b.call(200, "PATCH", b.path+"/accounts/"+b.accounts["8301"], obj{"cash_flow": "financing"})
	out = b.call(200, "GET", b.path+"/reports/cash-flow?from=2026-01-01&to=2026-12-31", nil)
	if total("operating") != "0" || total("financing") != "455" {
		t.Errorf("interest did not move: %v", out)
	}
}

func TestDraftsAndLineDetails(t *testing.T) {
	b := newBooks(t)
	center := b.call(201, "POST", b.path+"/cost-centers", obj{"code": "mkt", "name": "Marketing"})["id"].(string)
	branch := b.call(201, "POST", "/v1/companies/"+b.company+"/branches", obj{"code": "JKT", "name": "Jakarta"})["id"].(string)
	lines := []obj{
		{"account_id": b.accounts["6201"], "debit": "160000", "cost_center_id": center, "branch_id": branch, "currency": "USD", "foreign_amount": "10"},
		{"account_id": b.accounts["1113"], "credit": "150000"},
	}
	writer, _ := b.user("writer", b.role("Writer", "journal_draft.create", "journal_draft.read", "journal_draft.update"), b.company)
	draft := writer.call(201, "POST", b.path+"/journal-drafts", obj{"date": "2026-01-05", "description": "Iklan", "lines": lines})["id"].(string)
	post := "/journal-drafts/" + draft + "/post"
	if w := writer.send("POST", b.path+post, key("w"), nil); w.Code != 403 {
		t.Fatalf("the writer posted: %d", w.Code)
	}
	b.refuse(422, "invalid", post, nil) // out of balance, the draft stays
	lines[1]["credit"] = "160000"
	writer.call(200, "PATCH", b.path+"/journal-drafts/"+draft, obj{"lines": lines})
	j := b.send(201, post, nil)
	b.wantError(404, "not_found", "GET", b.path+"/journal-drafts/"+draft, nil)
	line := j["lines"].([]any)[0].(obj)
	if j["source_id"] != draft || line["cost_center_id"] != center || line["branch_id"] != branch || line["currency"] != "USD" || line["foreign_amount"] != "10" {
		t.Fatalf("details are lost: %v", j)
	}
	back := b.send(201, "/journals/"+j["id"].(string)+"/reverse", obj{"date": "2026-02-01"})["lines"].([]any)[0].(obj)
	if back["credit"] != "160000" || back["cost_center_id"] != center || back["foreign_amount"] != "10" {
		t.Fatalf("details are lost in the reversal: %v", back)
	}

	b.send(201, "/journals", b.entry("2026-01-06", "6201 1000", "1113 -1000"))
	for query, want := range map[string]string{"": "-161000", "&cost_center_id=" + center: "-160000", "&branch_id=" + branch: "-160000"} {
		if got := b.call(200, "GET", b.path+"/reports/profit-loss?from=2026-01-01&to=2026-01-31"+query, nil)["net_profit"]; got != want {
			t.Errorf("%q: want %s, got %v", query, want, got)
		}
	}
	lines[0]["foreign_amount"] = nil
	b.refuse(422, "invalid", "/journals", obj{"date": "2026-01-05", "description": "x", "lines": lines})
	b.wantError(409, "in_use", "DELETE", b.path+"/cost-centers/"+center, nil)
}

// Plugins use the core, never the other way around. Only the server knows both.
func TestCoreNeverImportsAPlugin(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "erp/internal/platform", "erp/internal/org", "erp/internal/employee", "erp/internal/ledger",
		"erp/internal/db", "erp/internal/shared/...").CombinedOutput()
	if err != nil {
		t.Fatal(err, string(out))
	}
	if strings.Contains(string(out), "erp/internal/plugins/") {
		t.Fatal("the core imports a plugin")
	}
}
