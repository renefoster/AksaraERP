package server_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"erp/internal/db"
)

func (tn tenant) contracts() string { return "/v1/companies/" + tn.company + "/employment-contracts" }

func fixedTerm(employee, start, end string) obj {
	return obj{"employee_id": employee, "kind": "fixed_term", "start_date": start, "end_date": end}
}

func with(in obj, field string, value any) obj {
	in[field] = value
	return in
}

// contract adds a contract and returns its id.
func (tn tenant) contract(in obj) string {
	tn.t.Helper()
	return tn.call(201, "POST", tn.contracts(), in)["id"].(string)
}

// wantInvalid checks that exactly one field is refused.
func (c client) wantInvalid(field, method, path string, body any) {
	c.t.Helper()
	e := c.call(422, method, path, body)["error"].(obj)
	if fields, _ := e["fields"].(obj); len(fields) != 1 || fields[field] == nil {
		c.t.Fatalf("%s %s %v: want only %s refused, got %v", method, path, body, field, e)
	}
}

func wantWarnings(t *testing.T, got obj, want ...string) {
	t.Helper()
	list, ok := got["warnings"].([]any) // always a list, never null
	codes := []string{}
	for _, w := range list {
		codes = append(codes, w.(string))
	}
	if !ok || !slices.Equal(codes, want) {
		t.Fatalf("want warnings %v, got %v", want, got)
	}
}

// wantContracts checks which contracts a list shows, in order of start date.
func (c client) wantContracts(path string, want ...string) {
	c.t.Helper()
	out := c.call(200, "GET", path, nil)
	got := []string{}
	for _, k := range out["data"].([]any) {
		got = append(got, k.(obj)["id"].(string))
	}
	if !slices.Equal(got, want) || out["total"] != float64(len(want)) {
		c.t.Fatalf("%s: want %v, got %v (total %v)", path, want, got, out["total"])
	}
}

func TestContractCRUD(t *testing.T) {
	tn := newTenant(t)
	jkt := tn.branch(tn.company, "JKT")
	ani, budi := tn.staff(tn.company, jkt, "Ani", nil), tn.staff(tn.company, jkt, "Budi", nil)
	path := tn.contracts()

	first := tn.call(201, "POST", path, fixedTerm(ani, "2027-01-01", "2027-12-31"))
	if first["employee_id"] != ani || first["kind"] != "fixed_term" || first["start_date"] != "2027-01-01" || first["end_date"] != "2027-12-31" ||
		first["extends_id"] != nil || first["ended_on"] != nil || first["end_reason"] != nil {
		t.Fatalf("wrong record: %v", first)
	}
	wantWarnings(t, first)
	id := first["id"].(string)
	item := path + "/" + id
	permanent := tn.contract(obj{"employee_id": budi, "kind": "permanent", "start_date": "2026-01-01"})
	tn.wantContracts(path, permanent, id)
	tn.wantContracts(path+"?employee_id="+ani, id)
	tn.wantContracts(path+"?kind=permanent", permanent)

	for _, c := range []struct {
		field string
		value any
	}{
		{"employee_id", "x"}, {"kind", "casual"}, {"start_date", "2027-02-30"}, {"start_date", ""}, {"end_date", nil},
		{"end_date", "2029-12-31"}, {"end_date", "soon"}, {"extends_id", "x"}, {"end_reason", "resigned"},
	} {
		tn.wantInvalid(c.field, "POST", path, with(fixedTerm(ani, "2030-01-01", "2030-12-31"), c.field, c.value))
	}
	tn.wantInvalid("end_date", "POST", path, with(fixedTerm(ani, "2030-01-01", "2030-12-31"), "kind", "permanent"))
	tn.wantInvalid("end_reason", "POST", path, with(fixedTerm(ani, "2030-01-01", "2030-12-31"), "ended_on", "2030-05-01"))
	for _, c := range [][2]string{{"2029-12-31", "resigned"}, {"2031-01-01", "resigned"}} {
		tn.wantInvalid("ended_on", "POST", path, with(with(fixedTerm(ani, "2030-01-01", "2030-12-31"), "ended_on", c[0]), "end_reason", c[1]))
	}
	for _, reason := range []string{"", " resigned ", "moved to Bali"} {
		tn.wantInvalid("end_reason", "PATCH", item, obj{"ended_on": "2027-05-01", "end_reason": reason})
	}

	// Dates can be corrected; what the contract is cannot.
	got := tn.call(200, "PATCH", item, obj{"start_date": "2027-01-02", "end_date": "2029-01-02"})
	if got["start_date"] != "2027-01-02" || got["employee_id"] != ani {
		t.Fatalf("patch changed the wrong fields: %v", got)
	}
	wantWarnings(t, got, "term_too_long")
	tn.wantInvalid("employee_id", "PATCH", item, obj{"employee_id": budi})
	tn.wantInvalid("extends_id", "PATCH", item, obj{"extends_id": permanent})
	tn.wantInvalid("kind", "PATCH", item, obj{"kind": "permanent", "end_date": nil})
	stale := tn.callWith(map[string]string{"If-Match": first["updated_at"].(string)}, 409, "PATCH", item, obj{"end_date": "2028-01-01"})
	if stale["error"].(obj)["code"] != "changed" {
		t.Fatal(stale)
	}

	// Warnings are computed, so the audit log does not have them.
	log := tn.call(200, "GET", "/v1/audit-log?entity=employment_contract", nil)
	if text, _ := json.Marshal(log); log["total"] != 3.0 || strings.Contains(string(text), "warnings") {
		t.Fatalf("wrong audit log: %s", text)
	}

	tn.wantError(409, "in_use", "DELETE", "/v1/companies/"+tn.company+"/employees/"+ani, nil)
	tn.call(204, "DELETE", item, nil)
	tn.wantError(404, "not_found", "GET", item, nil)
	tn.call(204, "DELETE", "/v1/companies/"+tn.company+"/employees/"+ani, nil)
}

func TestContractExtensions(t *testing.T) {
	tn := newTenant(t)
	jkt := tn.branch(tn.company, "JKT")
	ani, budi := tn.staff(tn.company, jkt, "Ani", nil), tn.staff(tn.company, jkt, "Budi", nil)
	path := tn.contracts()
	extend := func(id, start, end string) obj { return with(fixedTerm(ani, start, end), "extends_id", id) }

	before := tn.call(201, "POST", path, fixedTerm(ani, "2027-01-01", "2027-12-31"))
	first := before["id"].(string)
	tn.wantInvalid("start_date", "POST", path, extend(first, "2028-01-02", "2028-12-31"))
	tn.wantInvalid("start_date", "POST", path, extend(first, "2027-12-31", "2028-12-31"))
	tn.wantInvalid("extends_id", "POST", path, obj{"employee_id": ani, "kind": "permanent", "start_date": "2028-01-01", "extends_id": first})
	tn.wantError(422, "invalid_reference", "POST", path, extend(tn.id, "2028-01-01", "2028-12-31")) // no such contract
	// Budi cannot extend Ani's contract.
	tn.wantError(422, "invalid_reference", "POST", path, with(fixedTerm(budi, "2028-01-01", "2028-12-31"), "extends_id", first))

	second := tn.call(201, "POST", path, extend(first, "2028-01-01", "2028-12-31"))["id"].(string)
	if after := tn.call(200, "GET", path+"/"+first, nil); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatalf("the extension changed the earlier contract: %v, was %v", after, before)
	}
	tn.wantError(409, "duplicate", "POST", path, extend(first, "2028-01-01", "2028-06-30")) // only once

	// With an extension a contract stays as it is; the extension itself can still be corrected.
	for _, in := range []obj{{"end_date": "2027-11-30"}, {"ended_on": "2027-06-30", "end_reason": "resigned"}} {
		tn.wantError(409, "in_use", "PATCH", path+"/"+first, in)
	}
	tn.wantError(409, "in_use", "DELETE", path+"/"+first, nil)
	tn.call(200, "PATCH", path+"/"+second, obj{"end_date": "2028-06-30"})
	tn.wantInvalid("start_date", "PATCH", path+"/"+second, obj{"start_date": "2028-01-02"})
	tn.wantInvalid("extends_id", "PATCH", path+"/"+second, obj{"extends_id": nil})
	tn.call(204, "DELETE", path+"/"+second, nil)

	// Not after an early end, not even one on the last day, and never of a permanent contract.
	tn.call(200, "PATCH", path+"/"+first, obj{"ended_on": "2027-12-31", "end_reason": "resigned"})
	tn.wantInvalid("extends_id", "POST", path, extend(first, "2028-01-01", "2028-12-31"))
	tn.call(200, "PATCH", path+"/"+first, obj{"ended_on": nil, "end_reason": nil})
	tn.contract(extend(first, "2028-01-01", "2028-12-31"))
	permanent := tn.contract(obj{"employee_id": budi, "kind": "permanent", "start_date": "2027-01-01"})
	tn.wantInvalid("extends_id", "POST", path, with(fixedTerm(budi, "2028-01-01", "2028-12-31"), "extends_id", permanent))
}

func TestContractsDoNotOverlap(t *testing.T) {
	tn := newTenant(t)
	jkt := tn.branch(tn.company, "JKT")
	ani, budi := tn.staff(tn.company, jkt, "Ani", nil), tn.staff(tn.company, jkt, "Budi", nil)
	path := tn.contracts()
	first := tn.contract(fixedTerm(ani, "2027-01-01", "2027-12-31"))
	tn.contract(fixedTerm(budi, "2027-01-01", "2027-12-31")) // someone else
	tn.wantError(409, "overlap", "POST", path, fixedTerm(ani, "2027-12-31", "2028-06-30"))
	tn.wantError(409, "overlap", "POST", path, fixedTerm(ani, "2026-06-01", "2027-01-01"))
	tn.wantError(409, "overlap", "POST", path, obj{"employee_id": ani, "kind": "permanent", "start_date": "2026-01-01"})

	// After an early end the next one can start the day after.
	ended := tn.call(200, "PATCH", path+"/"+first, obj{"ended_on": "2027-06-30", "end_reason": "resigned"})
	if ended["ended_on"] != "2027-06-30" || ended["end_reason"] != "resigned" || ended["end_date"] != "2027-12-31" {
		t.Fatalf("wrong early end: %v", ended)
	}
	for _, reason := range []string{"mutual_agreement", "dismissed", "deceased", "other"} {
		tn.call(200, "PATCH", path+"/"+first, obj{"end_reason": reason})
	}
	tn.wantError(409, "overlap", "POST", path, obj{"employee_id": ani, "kind": "permanent", "start_date": "2027-06-30"})
	permanent := tn.contract(obj{"employee_id": ani, "kind": "permanent", "start_date": "2027-07-01"})
	tn.wantError(409, "overlap", "PATCH", path+"/"+first, obj{"ended_on": nil, "end_reason": nil})
	tn.wantError(409, "overlap", "POST", path, fixedTerm(ani, "2035-01-01", "2035-12-31"))
	tn.call(200, "PATCH", path+"/"+permanent, obj{"ended_on": "2034-12-31", "end_reason": "other"})
	tn.contract(fixedTerm(ani, "2035-01-01", "2035-12-31"))

	for i := range 20 { // two at once: one wins, the other gets a clear answer
		who := tn.staff(tn.company, jkt, fmt.Sprint("Twin ", i), nil)
		answers := make(chan *httptest.ResponseRecorder, 2)
		for _, start := range []string{"2027-01-01", "2027-06-01"} {
			go func() { answers <- tn.send("POST", path, nil, fixedTerm(who, start, "2027-12-31")) }()
		}
		a, b := <-answers, <-answers
		if a.Code != 201 {
			a, b = b, a
		}
		if a.Code != 201 || b.Code != 409 || !strings.Contains(b.Body.String(), `"overlap"`) {
			t.Fatalf("want 201 and 409 overlap, got %d %s and %d %s", a.Code, a.Body, b.Code, b.Body)
		}
	}
}

// The database keeps the rules by itself, also for code that skips the API's checks.
func TestDatabaseChecksContracts(t *testing.T) {
	tn := newTenant(t)
	jkt := tn.branch(tn.company, "JKT")
	ani, budi := tn.staff(tn.company, jkt, "Ani", nil), tn.staff(tn.company, jkt, "Budi", nil)
	first := tn.contract(fixedTerm(ani, "2027-01-01", "2027-12-31"))
	for _, c := range []struct {
		name, code, employee, values string // kind, start_date, end_date, extends_id, ended_on, end_reason
	}{
		{"kind", "23514", ani, `'casual', '2030-01-01', NULL, NULL, NULL, NULL`},
		{"fixed term without end", "23514", ani, `'fixed_term', '2030-01-01', NULL, NULL, NULL, NULL`},
		{"permanent with end", "23514", ani, `'permanent', '2030-01-01', '2030-12-31', NULL, NULL, NULL`},
		{"end before start", "23514", ani, `'fixed_term', '2030-01-01', '2029-12-31', NULL, NULL, NULL`},
		{"ended before start", "23514", ani, `'permanent', '2030-01-01', NULL, NULL, '2029-12-31', 'resigned'`},
		{"ended after the end", "23514", ani, `'fixed_term', '2030-01-01', '2030-12-31', NULL, '2031-01-01', 'resigned'`},
		{"ended without reason", "23514", ani, `'permanent', '2030-01-01', NULL, NULL, '2030-12-31', NULL`},
		{"reason without ended", "23514", ani, `'permanent', '2030-01-01', NULL, NULL, NULL, 'resigned'`},
		{"unknown reason", "23514", ani, `'permanent', '2030-01-01', NULL, NULL, '2030-12-31', 'moved to Bali'`},
		{"permanent extension", "23514", ani, `'permanent', '2030-01-01', NULL, $4, NULL, NULL`},
		{"extension of someone else's", "23503", budi, `'fixed_term', '2028-01-01', '2028-12-31', $4, NULL, NULL`},
		{"overlap", "23P01", ani, `'fixed_term', '2027-12-31', '2028-12-31', NULL, NULL, NULL`},
		{"valid extension", "", ani, `'fixed_term', '2028-01-01', '2028-12-31', $4, '2028-01-31', 'resigned'`},
		{"second extension", "23505", ani, `'fixed_term', '2031-01-01', '2031-12-31', $4, NULL, NULL`},
	} {
		err := db.With(t.Context(), app, db.Tenant, tn.id, func(tx pgx.Tx) error {
			if err := db.EnterCompany(t.Context(), tx, tn.company); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), `
				INSERT INTO employment_contracts (tenant_id, company_id, employee_id, kind, start_date, end_date, extends_id, ended_on, end_reason)
				SELECT $1, $2, $3, `+c.values+` WHERE $4::uuid IS NOT NULL`, tn.id, tn.company, c.employee, first)
			return err
		})
		var pgErr *pgconn.PgError
		errors.As(err, &pgErr)
		if c.code == "" && err != nil || c.code != "" && (pgErr == nil || pgErr.Code != c.code) {
			t.Errorf("%s: want SQLSTATE %q, got %v", c.name, c.code, err)
		}
	}
}

func TestContractWarnings(t *testing.T) {
	const long, longExtension, many = "term_too_long", "extension_too_long", "too_many_extensions"
	tn := newTenant(t)
	jkt := tn.branch(tn.company, "JKT")
	path := tn.contracts()
	for i, c := range []struct {
		start, end string
		want       []string
	}{
		{"2027-01-01", "2028-12-31", nil},
		{"2027-01-01", "2029-01-01", []string{long}},
		{"2028-02-29", "2030-02-28", nil},
		{"2028-02-29", "2030-03-01", []string{long}},
		{"2026-12-31", "2028-12-30", nil},
		{"2026-12-31", "2028-12-31", []string{long}},
		{"2030-03-01", "2032-02-29", nil}, // the last day is a leap day
		{"2030-03-01", "2032-03-01", []string{long}},
		{"2026-10-28", "2028-10-27", nil},
		{"2026-10-28", "2028-10-28", []string{long}},
		{"2026-10-27", "2036-12-31", nil}, // the law has no rule for contracts from before it
	} {
		who := tn.staff(tn.company, jkt, fmt.Sprint("Term ", i), nil)
		wantWarnings(t, tn.call(201, "POST", path, fixedTerm(who, c.start, c.end)), c.want...)
	}
	who := tn.staff(tn.company, jkt, "Permanent", nil)
	wantWarnings(t, tn.call(201, "POST", path, obj{"employee_id": who, "kind": "permanent", "start_date": "2027-01-01"}))

	type term struct {
		start, end string
		want       []string
	}
	for i, chain := range [][]term{
		{
			{"2027-01-01", "2027-12-31", nil},
			{"2028-01-01", "2028-12-31", nil},
			{"2029-01-01", "2029-12-31", nil},
			{"2030-01-01", "2030-12-31", []string{many}},
			{"2031-01-01", "2032-01-01", []string{longExtension, many}},
		},
		{
			{"2027-02-28", "2028-02-28", nil},
			{"2028-02-29", "2029-02-28", nil},
			{"2029-03-01", "2030-03-01", []string{longExtension}},
		},
		{ // from before the law: only rows that start under it, but all earlier extensions count
			{"2020-01-01", "2024-12-31", nil},
			{"2025-01-01", "2026-06-30", nil},
			{"2026-07-01", "2026-10-31", nil},
			{"2026-11-01", "2027-10-31", []string{many}},
		},
		{
			{"2020-01-01", "2026-10-27", nil},
			{"2026-10-28", "2027-10-28", []string{longExtension}},
		},
	} {
		who := tn.staff(tn.company, jkt, fmt.Sprint("Chain ", i), nil)
		var last any
		for _, k := range chain {
			got := tn.call(201, "POST", path, with(fixedTerm(who, k.start, k.end), "extends_id", last))
			wantWarnings(t, got, k.want...)
			last = got["id"]
			wantWarnings(t, tn.call(200, "GET", path+"/"+last.(string), nil), k.want...)
		}
		list := tn.call(200, "GET", path+"?employee_id="+who, nil)["data"].([]any)
		if len(list) != len(chain) {
			t.Fatalf("want %d contracts, got %v", len(chain), list)
		}
		for j, k := range chain {
			wantWarnings(t, list[j].(obj), k.want...)
		}
		// An early end does not change what was agreed.
		k := chain[len(chain)-1]
		wantWarnings(t, tn.call(200, "PATCH", path+"/"+last.(string), obj{"ended_on": k.start, "end_reason": "resigned"}), k.want...)
	}
}

// Counting a chain stops early; that must not change a warning far past the limit.
func TestWarningsOfALongChain(t *testing.T) {
	tn := newTenant(t)
	who := tn.staff(tn.company, tn.branch(tn.company, "JKT"), "Ani", nil)
	start := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	var last any
	const terms = 30
	for i := range terms {
		from, to := start.AddDate(0, i, 0), start.AddDate(0, i+1, -1)
		last = tn.contract(with(fixedTerm(who, from.Format(time.DateOnly), to.Format(time.DateOnly)), "extends_id", last))
	}
	list := tn.call(200, "GET", tn.contracts()+"?limit=200&employee_id="+who, nil)["data"].([]any)
	if len(list) != terms {
		t.Fatalf("want %d contracts, got %d", terms, len(list))
	}
	for i, k := range list {
		var want []string
		if i > 2 {
			want = []string{"too_many_extensions"}
		}
		wantWarnings(t, k.(obj), want...)
		wantWarnings(t, tn.call(200, "GET", tn.contracts()+"/"+k.(obj)["id"].(string), nil), want...)
	}
}

func TestContractsNearTheirEnd(t *testing.T) {
	tn := newTenant(t)
	jkt := tn.branch(tn.company, "JKT")
	path := tn.contracts()
	staff := func(name string) string { return tn.staff(tn.company, jkt, name, nil) }
	ani := staff("Ani")
	open := tn.contract(fixedTerm(ani, "2027-01-01", "2027-06-29"))
	tn.contract(fixedTerm(staff("Later"), "2027-01-02", "2027-06-30"))
	tn.contract(obj{"employee_id": staff("Permanent"), "kind": "permanent", "start_date": "2027-01-01"})
	tn.contract(with(with(fixedTerm(staff("Ended"), "2027-01-01", "2027-06-01"), "ended_on", "2027-02-01"), "end_reason", "resigned"))
	budi := staff("Budi")
	extended := tn.contract(fixedTerm(budi, "2027-01-03", "2027-03-31"))
	extension := tn.contract(with(fixedTerm(budi, "2027-04-01", "2027-05-31"), "extends_id", extended))

	tn.wantContracts(path+"?ending_before=2027-06-30", open, extension)
	tn.wantContracts(path+"?ending_before=2027-06-30&employee_id="+ani, open)
	tn.wantContracts(path + "?ending_before=2027-05-31")
	tn.wantInvalid("ending_before", "GET", path+"?ending_before=soon", nil)
}

func TestContractAccess(t *testing.T) {
	tn := newTenant(t)
	other := tn.call(201, "POST", "/v1/companies", obj{"code": "OTHER", "name": "Other"})["id"].(string)
	tn.enable(other, "employees")
	ani := tn.staff(tn.company, tn.branch(tn.company, "JKT"), "Ani", nil)
	path, otherPath := tn.contracts(), "/v1/companies/"+other+"/employment-contracts"
	in := fixedTerm(ani, "2027-01-01", "2027-12-31")
	id := tn.contract(in)

	stranger := newTenant(t)
	for _, c := range []struct {
		client
		path string
	}{{tn.client, otherPath}, {stranger.client, path}, {stranger.client, stranger.contracts()}} {
		c.wantError(404, "not_found", "GET", c.path+"/"+id, nil)
		c.wantError(404, "not_found", "PATCH", c.path+"/"+id, obj{})
		c.wantError(404, "not_found", "DELETE", c.path+"/"+id, nil)
	}
	// An employee, or a contract, of another company or tenant. The same dates give no hint.
	for _, c := range []struct {
		client
		path string
	}{{tn.client, otherPath}, {stranger.client, stranger.contracts()}} {
		c.wantContracts(c.path)
		c.wantError(422, "invalid_reference", "POST", c.path, in)
		c.wantError(422, "invalid_reference", "POST", c.path, with(fixedTerm(ani, "2028-01-01", "2028-12-31"), "extends_id", id))
	}
	sby := tn.staff(other, tn.branch(other, "SBY"), "Sari", nil)
	tn.wantError(422, "invalid_reference", "POST", otherPath, with(fixedTerm(sby, "2028-01-01", "2028-12-31"), "extends_id", id))

	reader, _ := tn.user("reader", tn.role("Reader", "employment_contract.read"), tn.company)
	reader.wantContracts(path, id)
	reader.call(200, "GET", path+"/"+id, nil)
	reader.wantError(403, "forbidden", "POST", path, in)
	reader.wantError(403, "forbidden", "PATCH", path+"/"+id, obj{})
	reader.wantError(403, "forbidden", "DELETE", path+"/"+id, nil)
	reader.wantError(403, "forbidden", "GET", otherPath, nil)
	clerk, _ := tn.user("clerk", tn.role("Clerk", "employee.read"), tn.company)
	clerk.wantError(403, "forbidden", "GET", path, nil)

	plugin := "/v1/companies/" + tn.company + "/plugins/employees"
	tn.call(200, "DELETE", plugin, nil)
	tn.wantError(403, "plugin_disabled", "GET", path, nil)
	tn.wantError(403, "plugin_disabled", "POST", path, in)
	tn.call(200, "PUT", plugin, nil)
	tn.wantContracts(path, id)
}
