package server_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"erp/internal/db"
	"erp/internal/platform"
)

func TestComparativeReports(t *testing.T) {
	b := newBooks(t)
	for _, j := range []obj{
		b.entry("2025-01-10", "1113 1000", "3101 -1000"),
		b.entry("2025-02-10", "1113 300", "4101 -300"),
		b.entry("2025-03-10", "8301 40", "1113 -40"), // only last year
		b.entry("2026-02-10", "1113 500", "4101 -500"),
		b.entry("2026-03-10", "6301 120", "1113 -120"), // only this year
		b.entry("2026-03-11", "1213 200", "1113 -200"),
	} {
		b.send(201, "/journals", j)
	}
	get := func(report string) obj { t.Helper(); return b.call(200, "GET", b.path+"/reports/"+report, nil) }
	rows := func(report obj) map[string]string { // code to "now previous"
		out := map[string]string{}
		for _, s := range report["sections"].([]any) {
			for _, r := range s.(obj)["data"].([]any) {
				out[r.(obj)["code"].(string)] = fmt.Sprint(r.(obj)["amount"], " ", r.(obj)["previous"])
			}
		}
		return out
	}
	want := func(name string, got, want any) {
		t.Helper()
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s: want %v, got %v", name, want, got)
		}
	}

	pl := get("profit-loss?from=2026-01-01&to=2026-12-31&compare_from=2025-01-01&compare_to=2025-12-31")
	want("profit now", pl["net_profit"], "380")
	want("profit before", pl["previous"].(obj)["net_profit"], "260")
	got := rows(pl)
	want("sales", got["4101"], "500 300")
	want("only this year", got["6301"], "120 0")
	want("only last year", got["8301"], "0 40")

	sheet := get("balance-sheet?date=2026-12-31&compare_date=2025-12-31")
	want("assets", sheet["total_assets"], "1640")
	want("assets before", sheet["previous"].(obj)["total_assets"], "1260")
	want("earlier profit before", sheet["previous"].(obj)["earlier_profit"], "0")
	got = rows(sheet)
	want("bank", got["1113"], "1440 1260")
	want("cash heading", got["1110"], "1440 1260")
	want("vehicle", got["1213"], "200 0")

	flow := get("cash-flow?from=2026-01-01&to=2026-12-31&compare_from=2025-01-01&compare_to=2025-12-31")
	want("change before", flow["previous"].(obj)["change"], "1260")
	want("investing", flow["investing"].(obj)["total"], "-200")
	want("investing before", flow["investing"].(obj)["previous_total"], "0")
	want("financing rows", len(flow["financing"].(obj)["data"].([]any)), 1) // capital, only last year

	if _, there := get("profit-loss?from=2026-01-01&to=2026-12-31")["previous"]; there {
		t.Error("a comparison nobody asked for")
	}
	b.wantError(400, "bad_request", "GET", b.path+"/reports/profit-loss?from=2026-01-01&to=2026-12-31&compare_from=2025-01-01", nil)

	// Every report downloads as Excel. ERP_XLSX_DIR keeps the files to open them by hand.
	b.call(200, "PATCH", "/v1/companies/"+b.company, obj{"name": "=HYPERLINK(1)"})
	for name, query := range map[string]string{
		"trial-balance": "from=2026-01-01&to=2026-12-31", "general-ledger": "limit=1&from=2025-01-01&to=2026-12-31&account_id=" + b.accounts["1113"],
		"profit-loss":   "from=2026-01-01&to=2026-12-31&compare_from=2025-01-01&compare_to=2025-12-31",
		"balance-sheet": "date=2026-12-31&compare_date=2025-12-31", "equity-changes": "from=2026-01-01&to=2026-12-31",
		"cash-flow": "from=2026-01-01&to=2026-12-31&compare_from=2025-01-01&compare_to=2025-12-31", "budget": "from=2026-01&to=2026-12",
	} {
		w := b.tenant.send("GET", b.path+"/reports/"+name+"?format=xlsx&"+query, nil, nil)
		if w.Code != 200 || !strings.HasPrefix(w.Body.String(), "PK") || !strings.Contains(w.Header().Get("Content-Disposition"), name+".xlsx") {
			t.Errorf("%s: %d %v", name, w.Code, w.Header())
		}
		if dir := os.Getenv("ERP_XLSX_DIR"); dir != "" {
			if err := os.WriteFile(filepath.Join(dir, name+".xlsx"), w.Body.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	b.wantError(400, "bad_request", "GET", b.path+"/reports/balance-sheet?date=2026-12-31&format=pdf", nil)
}

func TestBudgets(t *testing.T) {
	b := newBooks(t)
	center := b.call(201, "POST", b.path+"/cost-centers", obj{"code": "OPS", "name": "Operations"})["id"].(string)
	cell := func(code, month, amount string, center any) obj {
		return obj{"account_id": b.accounts[code], "month": month, "amount": amount, "cost_center_id": center}
	}
	set := func(status int, cells ...obj) {
		t.Helper()
		b.call(status, "PUT", b.path+"/budgets", obj{"data": cells})
	}
	set(204, cell("4101", "2026-01", "1000", nil), cell("4101", "2026-02", "1000", nil), cell("6301", "2026-01", "300", nil), cell("6301", "2026-01", "50", center))
	set(204, cell("6301", "2026-01", "200", nil), cell("4101", "2026-02", "0", nil)) // replaces one, removes one
	set(422)
	set(422, cell("1113", "2026-01", "1", nil)) // not income or cost
	set(422, cell("6300", "2026-01", "1", nil)) // a heading, or not there
	set(422, cell("6301", "2026-13", "1", nil))
	set(422, cell("6301", "2026-01", "-1", nil))
	set(422, cell("6301", "2026-01", "1", ""))
	if n := len(b.call(200, "GET", b.path+"/budgets?from=2026-01&to=2026-12", nil)["data"].([]any)); n != 3 {
		t.Fatalf("want 3 amounts, got %d", n)
	}

	j := b.entry("2026-01-31", "6301 270", "1113 -270")
	j["lines"].([]obj)[0]["cost_center_id"] = center
	b.send(201, "/journals", j)
	b.send(201, "/journals", b.entry("2026-01-31", "1113 900", "4101 -900"))
	b.send(201, "/journals", b.entry("2026-02-01", "1113 5", "4101 -5")) // outside the report

	check := func(query string, profit string, rows map[string]string) {
		t.Helper()
		out := b.call(200, "GET", b.path+"/reports/budget?from=2026-01&to=2026-01"+query, nil)
		line := func(v any) string {
			r := v.(obj)
			return fmt.Sprint(r["budget"], " ", r["actual"], " ", r["difference"])
		}
		if got := line(out["net_profit"]); got != profit {
			t.Errorf("%q profit: want %s, got %s", query, profit, got)
		}
		for _, s := range out["sections"].([]any) {
			for _, r := range s.(obj)["data"].([]any) {
				if want, ok := rows[r.(obj)["code"].(string)]; ok && line(r) != want {
					t.Errorf("%q %v: want %s, got %s", query, r.(obj)["code"], want, line(r))
				} else {
					delete(rows, r.(obj)["code"].(string))
				}
			}
		}
		if len(rows) > 0 {
			t.Errorf("%q: missing or wrong %v", query, rows)
		}
	}
	check("", "750 630 -120", map[string]string{"4101": "1000 900 -100", "6301": "250 270 20"})
	check("&cost_center_id="+center, "-50 -270 -220", map[string]string{"6301": "50 270 220"})
	b.wantError(400, "bad_request", "GET", b.path+"/reports/budget?from=2026-01-01&to=2026-01-31", nil)

	viewer, _ := b.user("viewer", b.roleID("Viewer"), "")
	viewer.wantError(403, "forbidden", "PUT", b.path+"/budgets", obj{"data": []obj{}})

	other := newBooks(t) // another tenant's account and cost center
	other.call(422, "PUT", other.path+"/budgets", obj{"data": []obj{cell("6301", "2026-01", "1", nil)}})
	mine := obj{"account_id": other.accounts["6301"], "month": "2026-01", "amount": "1", "cost_center_id": center}
	if w := other.tenant.send("PUT", other.path+"/budgets", nil, obj{"data": []obj{mine}}); w.Code < 400 || w.Code >= 500 {
		t.Errorf("another tenant's cost center: %d %s", w.Code, w.Body)
	}
	if n := len(other.call(200, "GET", other.path+"/budgets?from=2026-01&to=2026-12", nil)["data"].([]any)); n != 0 {
		t.Errorf("%d budgets in the other tenant", n)
	}
}

// The worker reads which companies use a plugin, and changes or reads nothing else of a tenant.
func TestWorkerSeesOnlyWhatItNeeds(t *testing.T) {
	b := newBooks(t)
	b.send(201, "/journals", b.entry("2026-01-05", "1111 1", "3101 -1"))
	try := func(to db.Context, sql string) (n int64, err error) {
		err = db.With(t.Context(), app, to, "on", func(tx pgx.Tx) error {
			tag, err := tx.Exec(t.Context(), sql)
			n = tag.RowsAffected()
			return err
		})
		return n, err
	}
	if n, err := try(db.Worker, `SELECT 1 FROM companies`); err != nil || n == 0 {
		t.Fatal(n, err)
	}
	for _, sql := range []string{`UPDATE companies SET name = 'x'`, `DELETE FROM company_plugins`, `SELECT 1 FROM branches`,
		`SELECT 1 FROM members`, `SELECT 1 FROM accounts`, `SELECT 1 FROM journals`, `SELECT 1 FROM budgets`, `SELECT 1 FROM audit_log`} {
		if n, err := try(db.Worker, sql); err == nil && n > 0 {
			t.Errorf("the worker may run %s", sql)
		}
	}
	// Outside the worker the same query finds nothing, also on a connection the worker used.
	if n, err := try(db.Email, `SELECT 1 FROM companies`); err == nil && n > 0 {
		t.Error("companies of all tenants are visible outside the worker")
	}
}

func TestRecurringJournals(t *testing.T) {
	b := newBooks(t)
	year := time.Now().Year()
	date := func(rest string) string { return fmt.Sprintf("%d-%s", year, rest) }
	in := b.entry("", "6301 100", "1113 -100")
	delete(in, "date")
	in["description"], in["start_date"] = "Rent", date("01-31") // never more than a year ago
	path := b.path + "/recurring-journals"
	rent := b.call(201, "POST", path, in)
	if rent["next_date"] != date("01-31") || rent["every_months"] != float64(1) {
		t.Fatal(rent)
	}
	ending := b.entry("", "6301 7", "1113 -7")
	delete(ending, "date")
	ending["description"], ending["start_date"], ending["end_date"], ending["every_months"] = "Ends", date("02-01"), date("03-31"), 2
	b.call(201, "POST", path, ending)
	for field, bad := range map[string]any{"every_months": 13, "start_date": fmt.Sprintf("%d-01-01", year-2), "end_date": date("01-30"), "description": " "} {
		wrong := obj{}
		for k, v := range in {
			wrong[k] = v
		}
		wrong[field] = bad
		if out := b.call(422, "POST", path, wrong); out["error"].(obj)["fields"].(obj)[field] == nil {
			t.Error(field, out)
		}
	}

	day := func(d string) {
		t.Helper()
		if err := router.QueueDaily(t.Context(), d); err != nil {
			t.Fatal(err)
		}
	}
	dates := func() (out []string) {
		for _, d := range b.call(200, "GET", b.path+"/journal-drafts?limit=200", nil)["data"].([]any) {
			out = append(out, d.(obj)["date"].(string)+" "+d.(obj)["description"].(string))
		}
		return out
	}
	day(date("01-30"))
	deliver(t)
	if got := dates(); len(got) != 0 {
		t.Fatalf("too early: %v", got)
	}
	day(date("02-01"))
	day(date("02-01")) // another server
	b.wantRows("event_queue", 1)
	day(date("04-15")) // before the older day was handled
	b.wantRows("event_queue", 1)
	deliver(t)
	b.wantRows("event_queue", 0)
	short := time.Date(year, 3, 0, 0, 0, 0, 0, time.UTC).Format(time.DateOnly) // last day of February
	if got, want := fmt.Sprint(dates()), fmt.Sprint([]string{date("03-31") + " Rent", short + " Rent", date("02-01") + " Ends", date("01-31") + " Rent"}); got != want {
		t.Fatalf("want %s, got %s", want, got)
	}
	day(date("04-15")) // another server, later
	b.wantRows("event_queue", 0)
	day(date("04-16"))
	deliver(t)
	if got := dates(); len(got) != 4 {
		t.Fatalf("made again: %v", got)
	}

	// Switched off or suspended: nothing is made, and it catches up afterwards.
	now := b.call(200, "GET", path+"/"+rent["id"].(string), nil)
	if now["made"] != float64(3) || now["next_date"] != date("04-30") {
		t.Fatal(now)
	}
	if err := platform.SetTenantActive(t.Context(), owner, b.slug, false); err != nil {
		t.Fatal(err)
	}
	day(date("05-01"))
	day(date("05-02"))
	deliver(t)
	b.wantRows("journal_drafts", 4)
	b.wantRows("event_queue", 1)
	if err := platform.SetTenantActive(t.Context(), owner, b.slug, true); err != nil {
		t.Fatal(err)
	}
	day(date("05-03"))
	deliver(t)
	b.wantRows("journal_drafts", 5)
	b.call(200, "DELETE", "/v1/companies/"+b.company+"/plugins/accounting", nil)
	day(date("06-30"))
	b.wantRows("event_queue", 0)
}
