package server_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"erp/internal/db"
	"erp/internal/shared/secret"
)

// branch adds a branch and returns its id.
func (tn tenant) branch(company, code string) string {
	tn.t.Helper()
	return tn.call(201, "POST", "/v1/companies/"+company+"/branches", obj{"code": code, "name": code})["id"].(string)
}

func TestEmployeeCRUD(t *testing.T) {
	tn := newTenant(t)
	path := "/v1/companies/" + tn.company + "/employees"
	jkt, bdg := tn.branch(tn.company, "JKT"), tn.branch(tn.company, "BDG")

	ani := tn.call(201, "POST", path, obj{"name": " Ani ", "position": " Cashier ", "branch_id": jkt})
	if ani["name"] != "Ani" || ani["position"] != "Cashier" || ani["status"] != "active" || ani["branch_id"] != jkt {
		t.Fatalf("defaults or normalization wrong: %v", ani)
	}
	tn.call(201, "POST", path, obj{"name": "Budi", "position": "Driver", "branch_id": bdg, "status": "inactive"})
	for query, want := range map[string]string{"q=ani": "Ani", "q=driv": "Budi", "status=inactive": "Budi", "branch_id=" + jkt: "Ani"} {
		got := tn.call(200, "GET", path+"?"+query, nil)
		if got["total"] != 1.0 || got["data"].([]any)[0].(obj)["name"] != want {
			t.Fatalf("%s: want only %s, got %v", query, want, got)
		}
	}

	for field, value := range map[string]any{"name": " ", "position": strings.Repeat("x", 201), "branch_id": "", "status": "fired"} {
		in := obj{"name": "X", "position": "X", "branch_id": jkt}
		in[field] = value
		e := tn.call(422, "POST", path, in)["error"].(obj)
		if fields, _ := e["fields"].(obj); len(fields) != 1 || fields[field] == nil {
			t.Fatalf("%s: wrong error %v", field, e)
		}
	}
	tn.wantError(400, "bad_request", "POST", path, obj{"name": "X", "position": "X", "branch_id": jkt, "id_number": "1"})

	item := path + "/" + ani["id"].(string)
	tn.wantError(422, "invalid", "PATCH", item, obj{"status": "fired"})
	if got := tn.call(200, "PATCH", item, obj{"branch_id": bdg}); got["branch_id"] != bdg || got["name"] != "Ani" {
		t.Fatalf("patch changed the wrong fields: %v", got)
	}
	tn.callWith(map[string]string{"If-Match": ani["updated_at"].(string)}, 409, "PATCH", item, obj{"name": "Old"})
	tn.call(204, "DELETE", item, nil)
	tn.wantError(404, "not_found", "GET", item, nil)
}

func TestEmployeesStayInTheirCompany(t *testing.T) {
	tn := newTenant(t)
	other := tn.call(201, "POST", "/v1/companies", obj{"code": "OTHER", "name": "Other"})["id"].(string)
	tn.enable(other, "employees")
	tn.enableMFA()
	path, otherPath := "/v1/companies/"+tn.company+"/employees", "/v1/companies/"+other+"/employees"
	in := obj{"name": "Ani", "position": "Cashier", "branch_id": tn.branch(tn.company, "JKT")}
	id := tn.call(201, "POST", path, in)["id"].(string)
	tn.call(201, "POST", path+"/"+id+"/private", obj{"id_number": "3171"})

	stranger := newTenant(t)
	stranger.enableMFA()
	for _, c := range []struct {
		client
		path string
	}{{tn.client, otherPath}, {stranger.client, path}, {stranger.client, "/v1/companies/" + stranger.company + "/employees"}} {
		for _, item := range []string{c.path + "/" + id, c.path + "/" + id + "/private"} {
			c.wantError(404, "not_found", "GET", item, nil)
			c.wantError(404, "not_found", "PATCH", item, obj{})
			c.wantError(404, "not_found", "DELETE", item, nil)
		}
	}
	tn.wantError(422, "invalid_reference", "POST", otherPath+"/"+id+"/private", obj{"id_number": "1"})
	stranger.wantError(422, "invalid_reference", "POST", "/v1/companies/"+stranger.company+"/employees/"+id+"/private", obj{"id_number": "1"})

	// A branch of another company or tenant.
	tn.wantError(422, "invalid_reference", "POST", otherPath, in)
	stranger.wantError(422, "invalid_reference", "POST", "/v1/companies/"+stranger.company+"/employees", in)
	tn.wantError(422, "invalid_reference", "PATCH", path+"/"+id, obj{"branch_id": tn.branch(other, "SBY")})

	clerk, _ := tn.user("clerk", tn.role("HR", "employee.read", "sensitive.employee_private.read"), tn.company)
	clerk.enableMFA()
	clerk.call(200, "GET", path+"/"+id+"/private", nil)
	clerk.wantError(403, "forbidden", "GET", otherPath, nil)
	clerk.wantError(403, "forbidden", "GET", otherPath+"/"+id+"/private", nil)
}

func TestEmployeePrivateData(t *testing.T) {
	const idNumber, bank, newBank = "3171-PRIVATE-ID", "BCA-5551234", "BNI-7779876"
	tn := newTenant(t)
	path := "/v1/companies/" + tn.company + "/employees"
	id := tn.call(201, "POST", path, obj{"name": "Ani", "position": "Cashier", "branch_id": tn.branch(tn.company, "JKT")})["id"].(string)
	item := path + "/" + id
	private := item + "/private"

	for _, method := range []string{"GET", "POST", "PATCH", "DELETE"} { // an owner without two-factor login
		tn.wantError(403, "mfa_required", method, private, obj{})
	}
	tn.enableMFA()
	tn.wantError(404, "not_found", "GET", private, nil)
	tn.wantError(422, "invalid", "POST", private, obj{"id_number": " "})
	tn.wantError(422, "invalid", "POST", private, obj{"bank_account": strings.Repeat("1", 101)})
	first := tn.call(201, "POST", private, obj{"id_number": " " + idNumber + " ", "bank_account": bank})
	if first["id"] != id || first["id_number"] != idNumber || first["bank_account"] != bank {
		t.Fatalf("wrong record: %v", first)
	}
	tn.wantError(409, "duplicate", "POST", private, obj{"id_number": "2"})
	if got := tn.call(200, "PATCH", private, obj{"bank_account": newBank}); got["id_number"] != idNumber || got["bank_account"] != newBank {
		t.Fatalf("patch changed the wrong fields: %v", got)
	}
	stale := tn.callWith(map[string]string{"If-Match": first["updated_at"].(string)}, 409, "PATCH", private, obj{"bank_account": "1"})
	if stale["error"].(obj)["code"] != "changed" {
		t.Fatal(stale)
	}

	admin, _ := tn.user("admin", tn.roleID("Administrator"), "")
	viewer, _ := tn.user("viewer", tn.roleID("Viewer"), "")
	for _, c := range []client{admin, viewer} {
		c.enableMFA() // so that only the permission can refuse
		for _, method := range []string{"GET", "POST", "PATCH", "DELETE"} {
			c.wantError(403, "forbidden", method, private, obj{})
		}
	}

	// Nothing private in the basics, the audit log or the stored columns.
	log := tn.call(200, "GET", "/v1/audit-log?entity=sensitive.employee_private", nil)
	if log["total"] != 2.0 {
		t.Fatalf("want a create and an update in the audit log: %v", log)
	}
	seen, _ := json.Marshal([]any{log, tn.call(200, "GET", "/v1/audit-log", nil), tn.call(200, "GET", path, nil), tn.call(200, "GET", item, nil)})
	var stored string
	err := db.With(t.Context(), owner, db.Tenant, tn.id, func(tx pgx.Tx) error {
		if err := db.EnterCompany(t.Context(), tx, tn.company); err != nil {
			return err
		}
		return tx.QueryRow(t.Context(), `SELECT id_number::text || bank_account::text FROM employee_private`).Scan(&stored)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{idNumber, bank, newBank} {
		if strings.Contains(string(seen), value) {
			t.Fatalf("%q is shown outside the private routes: %s", value, seen)
		}
		if strings.Contains(stored, fmt.Sprintf("%x", value)) {
			t.Fatalf("%q is readable in the database", value)
		}
	}
	for _, field := range []string{"id_number", "bank_account"} {
		if _, found := tn.call(200, "GET", item, nil)[field]; found {
			t.Fatalf("the basics contain %s", field)
		}
	}

	// Without the plugin the basics still work and the data is kept.
	plugin := "/v1/companies/" + tn.company + "/plugins/employees"
	tn.call(200, "DELETE", plugin, nil)
	tn.wantError(403, "plugin_disabled", "GET", private, nil)
	tn.call(200, "PATCH", item, obj{"position": "Supervisor"})
	tn.call(200, "PUT", plugin, nil)

	// employee.delete alone cannot destroy private data or contracts.
	clerk, _ := tn.user("clerk", tn.role("Clerk", "employee.read", "employee.delete"), tn.company)
	clerk.wantError(409, "in_use", "DELETE", item, nil)
	if got := tn.call(200, "GET", private, nil); got["id_number"] != idNumber || got["bank_account"] != newBank {
		t.Fatalf("private data changed: %v", got)
	}
	tn.call(204, "DELETE", private, nil)
	tn.wantError(404, "not_found", "GET", private, nil)
	tn.exec(tn.company, `INSERT INTO employment_contracts (tenant_id, company_id, employee_id, start_date, kind)
		VALUES ($1, $2, $3, '2026-01-01', 'permanent')`, tn.id, tn.company, id)
	clerk.wantError(409, "in_use", "DELETE", item, nil)
	tn.wantRows("employment_contracts", 1)
	tn.exec(tn.company, `DELETE FROM employment_contracts`)
	clerk.call(204, "DELETE", item, nil)
}

// staff adds an employee; extra adds fields. It returns the id.
func (tn tenant) staff(company, branch, name string, extra obj) string {
	tn.t.Helper()
	in := obj{"name": name, "position": "Staff", "branch_id": branch}
	for k, v := range extra {
		in[k] = v
	}
	return tn.call(201, "POST", "/v1/companies/"+company+"/employees", in)["id"].(string)
}

// wantNames checks which employees a list shows, in order of name.
func (c client) wantNames(path string, want ...string) {
	c.t.Helper()
	out := c.call(200, "GET", path, nil)
	got := []string{}
	for _, e := range out["data"].([]any) {
		got = append(got, e.(obj)["name"].(string))
	}
	if strings.Join(got, ",") != strings.Join(want, ",") || out["total"] != float64(len(want)) {
		c.t.Fatalf("%s: want %v, got %v (total %v)", path, want, got, out["total"])
	}
}

func TestOwnAndTeamAccess(t *testing.T) {
	const own, team = "/v1/my/employees", "/v1/my/team"
	tn := newTenant(t)
	tn.enableMFA() // linking a login needs it
	other := tn.call(201, "POST", "/v1/companies", obj{"code": "OTHER", "name": "Other"})["id"].(string)
	jkt, bdg := tn.branch(tn.company, "JKT"), tn.branch(other, "BDG")
	none := tn.role("None")
	boss, bossID := tn.user("boss", none, "")
	lead, leadID := tn.user("lead", none, "")
	worker, workerID := tn.user("worker", none, "")
	outsider, _ := tn.user("outsider", none, "")

	// Boss manages Lead and Peer, Lead manages Worker; in the other company Lead manages Far.
	path := "/v1/companies/" + tn.company + "/employees"
	bossEmp := tn.staff(tn.company, jkt, "Boss", obj{"member_id": bossID})
	leadEmp := tn.staff(tn.company, jkt, "Lead", obj{"member_id": leadID, "manager_id": bossEmp})
	peerEmp := tn.staff(tn.company, jkt, "Peer", obj{"manager_id": bossEmp})
	workerEmp := tn.staff(tn.company, jkt, "Worker", obj{"member_id": workerID, "manager_id": leadEmp})
	leadOther := tn.staff(other, bdg, "Lead Other", obj{"member_id": leadID})
	tn.staff(other, bdg, "Far", obj{"manager_id": leadOther})
	tn.staff(other, bdg, "Unlinked", nil)

	boss.wantNames(own, "Boss")
	boss.wantNames(team, "Lead", "Peer")
	lead.wantNames(own, "Lead", "Lead Other")
	lead.wantNames(team, "Far", "Worker")
	worker.wantNames(own, "Worker")
	worker.wantNames(team)
	for _, c := range []client{outsider, tn.client} { // no record: nothing, not even for the Owner
		c.wantNames(own)
		c.wantNames(team)
	}

	// HR uses the ordinary routes, which stay closed to people without the permission.
	tn.wantNames(path+"?manager_id="+bossEmp, "Lead", "Peer")
	for _, c := range []client{boss, lead, worker} {
		c.wantError(403, "forbidden", "GET", path, nil)
		c.wantError(403, "forbidden", "GET", path+"/"+workerEmp, nil)
		c.wantError(403, "forbidden", "PATCH", path+"/"+workerEmp, obj{"name": "X"})
	}

	// Filters only narrow.
	lead.wantNames(team + "?manager_id=" + bossEmp)
	lead.wantNames(team + "?q=peer")
	lead.wantNames(team+"?q=work", "Worker")
	lead.wantNames(team + "?status=inactive")
	lead.wantNames(team+"?member_id="+bossID, "Far", "Worker")
	worker.wantNames(own + "?manager_id=" + bossEmp)
	worker.wantNames(own + "?q=boss")
	worker.wantNames(own+"?member_id="+bossID, "Worker")

	// The same person in another tenant: the two stay apart.
	var email string
	err := db.With(t.Context(), owner, db.Tenant, tn.id, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT email FROM member_list WHERE id = $1`, leadID).Scan(&email)
	})
	if err != nil {
		t.Fatal(err)
	}
	b := newTenant(t)
	b.enableMFA()
	b.join(email, b.role("None"), "")
	leadB := client{t, lead.token, b.id}
	leadB.wantNames(own)
	leadB.wantNames(team)
	branchB := b.branch(b.company, "SBY")
	leadBEmp := b.staff(b.company, branchB, "Lead B", obj{"member_id": leadB.call(200, "GET", "/v1/access", nil)["member_id"]})
	b.staff(b.company, branchB, "Worker B", obj{"manager_id": leadBEmp})
	leadB.wantNames(own, "Lead B")
	leadB.wantNames(team, "Worker B")
	client{t, worker.token, b.id}.wantError(403, "not_a_member", "GET", own, nil)

	// An inactive company stays readable, as everywhere else.
	tn.call(200, "PATCH", "/v1/companies/"+other, obj{"active": false})
	lead.wantNames(own, "Lead", "Lead Other")
	lead.wantNames(team, "Far", "Worker")

	// Changes count at once: another manager, an inactive manager, no manager, no login, no membership.
	tn.call(200, "PATCH", path+"/"+peerEmp, obj{"manager_id": leadEmp})
	boss.wantNames(team, "Lead")
	lead.wantNames(team, "Far", "Peer", "Worker")
	tn.call(200, "PATCH", path+"/"+leadEmp, obj{"status": "inactive"})
	lead.wantNames(team, "Far")
	lead.wantNames(own, "Lead", "Lead Other")
	boss.wantNames(team, "Lead")
	if got := tn.call(200, "PATCH", path+"/"+leadEmp, obj{"manager_id": nil}); got["manager_id"] != nil || got["member_id"] != leadID {
		t.Fatalf("null cleared the wrong fields: %v", got)
	}
	boss.wantNames(team)
	if got := tn.call(200, "PATCH", path+"/"+workerEmp, obj{"member_id": nil}); got["member_id"] != nil || got["manager_id"] != leadEmp {
		t.Fatalf("null cleared the wrong fields: %v", got)
	}
	worker.wantNames(own)
	tn.call(200, "PATCH", "/v1/members/"+bossID, obj{"active": false})
	boss.wantError(403, "not_a_member", "GET", own, nil)
	boss.wantError(403, "not_a_member", "GET", team, nil)
}

func TestOwnPrivateData(t *testing.T) {
	const idNumber, bank = "3171-OWN-ID", "BCA-OWN-BANK"
	tn := newTenant(t)
	tn.enableMFA()
	jkt := tn.branch(tn.company, "JKT")
	none := tn.role("None")
	lead, leadID := tn.user("lead", none, "")
	worker, workerID := tn.user("worker", none, "")
	peer, peerID := tn.user("peer", none, "")
	path := "/v1/companies/" + tn.company + "/employees"
	leadEmp := tn.staff(tn.company, jkt, "Lead", obj{"member_id": leadID})
	workerEmp := tn.staff(tn.company, jkt, "Worker", obj{"member_id": workerID, "manager_id": leadEmp})
	tn.staff(tn.company, jkt, "Peer", obj{"member_id": peerID, "manager_id": leadEmp})
	tn.call(201, "POST", path+"/"+workerEmp+"/private", obj{"id_number": idNumber, "bank_account": bank})
	private := func(id string) string { return "/v1/my/employees/" + id + "/private" }

	worker.wantError(403, "mfa_required", "GET", private(workerEmp), nil)
	stranger := newTenant(t)
	for _, c := range []client{worker, lead, peer, stranger.client} {
		c.enableMFA()
	}
	wantOwn := func(c client) {
		t.Helper()
		if got := c.call(200, "GET", private(workerEmp), nil); got["id_number"] != idNumber || got["bank_account"] != bank {
			t.Fatalf("wrong private data: %v", got)
		}
	}
	wantOwn(worker)
	// Others get the answer of an unknown id, whatever their role; so does a person without a private record.
	for _, c := range []client{lead, peer, tn.client, stranger.client} {
		c.wantError(404, "not_found", "GET", private(workerEmp), nil)
	}
	for _, id := range []string{leadEmp, tn.company, "x"} {
		lead.wantError(404, "not_found", "GET", private(id), nil)
	}

	// The lists never contain it, also not with two-factor login.
	for _, body := range []string{worker.send("GET", "/v1/my/employees", nil, nil).Body.String(), lead.send("GET", "/v1/my/team", nil, nil).Body.String()} {
		if !strings.Contains(body, "Worker") {
			t.Fatalf("no record in %s", body)
		}
		for _, secret := range []string{"id_number", "bank_account", idNumber, bank} {
			if strings.Contains(body, secret) {
				t.Fatalf("private data in %s", body)
			}
		}
	}

	company := "/v1/companies/" + tn.company
	tn.call(200, "PATCH", company, obj{"active": false})
	wantOwn(worker)
	tn.call(200, "PATCH", company, obj{"active": true})

	// Only the person learns that the plugin is off.
	tn.call(200, "DELETE", company+"/plugins/employees", nil)
	worker.wantError(403, "plugin_disabled", "GET", private(workerEmp), nil)
	lead.wantError(404, "not_found", "GET", private(workerEmp), nil)
	tn.call(200, "PUT", company+"/plugins/employees", nil)

	tn.call(200, "PATCH", path+"/"+workerEmp, obj{"member_id": nil})
	worker.wantError(404, "not_found", "GET", private(workerEmp), nil)
	successor, successorID := tn.user("successor", none, "")
	successor.enableMFA()
	tn.call(200, "PATCH", path+"/"+workerEmp, obj{"member_id": successorID})
	wantOwn(successor)
	worker.wantError(404, "not_found", "GET", private(workerEmp), nil)
}

func TestEmployeeLinksAreChecked(t *testing.T) {
	tn, stranger := newTenant(t), newTenant(t)
	tn.enableMFA()
	other := tn.call(201, "POST", "/v1/companies", obj{"code": "OTHER", "name": "Other"})["id"].(string)
	jkt, bdg := tn.branch(tn.company, "JKT"), tn.branch(other, "BDG")
	path := "/v1/companies/" + tn.company + "/employees"
	ani := tn.staff(tn.company, jkt, "Ani", obj{"member_id": tn.memberID})
	budi := tn.staff(tn.company, jkt, "Budi", obj{"manager_id": ani})
	far := tn.staff(other, bdg, "Far", obj{"member_id": tn.memberID}) // the same login in another company is fine

	tn.wantError(422, "invalid", "PATCH", path+"/"+budi, obj{"manager_id": budi})
	for _, c := range []struct {
		status             int
		code, field, value string
	}{
		{422, "invalid", "manager_id", "x"},
		{422, "invalid", "member_id", ""},
		{422, "invalid_reference", "manager_id", far},
		{422, "invalid_reference", "manager_id", tn.memberID},
		{422, "invalid_reference", "member_id", stranger.memberID},
		{409, "duplicate", "member_id", tn.memberID},
	} {
		tn.wantError(c.status, c.code, "PATCH", path+"/"+budi, obj{c.field: c.value})
		tn.wantError(c.status, c.code, "POST", path, obj{"name": "New", "position": "Staff", "branch_id": jkt, c.field: c.value})
	}
	tn.wantError(409, "in_use", "DELETE", path+"/"+ani, nil)
	tn.call(200, "PATCH", path+"/"+budi, obj{"manager_id": nil})
	tn.call(204, "DELETE", path+"/"+ani, nil)
}

// Whoever is linked can read the private data, so linking must not be a way around its permission.
func TestLinkingNeedsAccessToPrivateData(t *testing.T) {
	tn := newTenant(t)
	tn.enableMFA()
	jkt := tn.branch(tn.company, "JKT")
	path := "/v1/companies/" + tn.company + "/employees"
	basic := []string{"employee.read", "employee.create", "employee.update"}
	hr, hrID := tn.user("hr", tn.role("HR", basic...), "")
	hr.enableMFA()
	ani, budi := tn.staff(tn.company, jkt, "Ani", nil), tn.staff(tn.company, jkt, "Budi", nil)
	link := obj{"member_id": hrID}
	newLinked := obj{"name": "Me", "position": "HR", "branch_id": jkt, "member_id": hrID}
	refused := func(c client, code string) {
		t.Helper()
		c.wantError(403, code, "POST", path, newLinked)
		c.wantError(403, code, "PATCH", path+"/"+ani, link)
		tn.wantNames(path, "Ani", "Budi")
		if got := tn.call(200, "GET", path+"/"+ani, nil); got["member_id"] != nil {
			t.Fatalf("a refused link was saved: %v", got)
		}
	}

	refused(hr, "forbidden")
	tn.call(200, "DELETE", "/v1/companies/"+tn.company+"/plugins/employees", nil)
	refused(hr, "forbidden") // the plugin can be switched on later
	tn.call(200, "PUT", "/v1/companies/"+tn.company+"/plugins/employees", nil)
	tn.call(201, "POST", path+"/"+ani+"/private", obj{"id_number": "3171"})
	refused(hr, "forbidden")

	// The permission in another company does not count here.
	other := tn.call(201, "POST", "/v1/companies", obj{"code": "OTHER", "name": "Other"})["id"].(string)
	full := tn.role("Full HR", append(basic, "sensitive.employee_private.read")...)
	tn.call(200, "PUT", "/v1/members/"+hrID+"/roles", obj{"data": []obj{
		{"role_id": tn.roleID("HR")}, {"role_id": full, "company_id": other}}})
	refused(hr, "forbidden")

	senior, seniorID := tn.user("senior", full, tn.company)
	refused(senior, "mfa_required")
	senior.enableMFA()
	senior.call(200, "PATCH", path+"/"+ani, obj{"member_id": seniorID})
	senior.call(201, "POST", path, newLinked)

	// Without the permission: everything else on a linked employee, the same link again, and unlinking.
	got := hr.call(200, "PATCH", path+"/"+ani, obj{"name": "Ani B", "manager_id": budi, "status": "inactive", "member_id": strings.ToUpper(seniorID)})
	if got["name"] != "Ani B" || got["manager_id"] != budi || got["status"] != "inactive" || got["member_id"] != seniorID {
		t.Fatalf("wrong update: %v", got)
	}
	hr.wantError(403, "forbidden", "PATCH", path+"/"+ani, link)
	if got := hr.call(200, "PATCH", path+"/"+ani, obj{"member_id": nil}); got["member_id"] != nil {
		t.Fatalf("not unlinked: %v", got)
	}
	hr.wantError(403, "forbidden", "PATCH", path+"/"+ani, obj{"member_id": seniorID})
}

// An update answers with the whole record, so it needs the read permission too.
func TestPrivateUpdateNeedsRead(t *testing.T) {
	tn := newTenant(t)
	tn.enableMFA()
	private := "/v1/companies/" + tn.company + "/employees/" + tn.staff(tn.company, tn.branch(tn.company, "JKT"), "Ani", nil) + "/private"
	saved := tn.call(201, "POST", private, obj{"id_number": "3171-SECRET", "bank_account": "BCA-1"})
	version := map[string]string{"If-Match": saved["updated_at"].(string)}
	writer, _ := tn.user("writer", tn.role("Writer", "sensitive.employee_private.update"), tn.company)
	editor, _ := tn.user("editor", tn.role("Editor", "sensitive.employee_private.update", "sensitive.employee_private.read"), tn.company)
	writer.enableMFA()
	editor.enableMFA()
	for _, body := range []obj{{}, {"bank_account": "BCA-2"}} {
		res := writer.send("PATCH", private, version, body)
		if res.Code != 403 || strings.Contains(res.Body.String(), "3171-SECRET") || strings.Contains(res.Body.String(), "BCA-") {
			t.Fatalf("got %d %s", res.Code, res.Body)
		}
	}
	if got := editor.call(200, "PATCH", private, obj{}); got["bank_account"] != "BCA-1" {
		t.Fatalf("a refused update was saved: %v", got)
	}
	if got := editor.call(200, "PATCH", private, obj{"bank_account": nil}); got["bank_account"] != nil || got["id_number"] != "3171-SECRET" {
		t.Fatalf("wrong record: %v", got)
	}
}

// Someone who can write to the database, but has no key, cannot move a value to where they may read it.
func TestPrivateValuesOnlyOpenInTheirPlace(t *testing.T) {
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	defer slog.SetDefault(previous)

	tn := newTenant(t)
	tn.enable(tn.company, "base", "extra")
	tn.enableMFA()
	branch := tn.branch(tn.company, "JKT")
	path := "/v1/companies/" + tn.company + "/employees/"
	ani, budi := tn.staff(tn.company, branch, "Ani", nil), tn.staff(tn.company, branch, "Budi", nil)
	tn.call(201, "POST", path+ani+"/private", obj{"id_number": "ID-ANI", "bank_account": "BANK-ANI"})
	tn.call(201, "POST", path+budi+"/private", obj{"id_number": "ID-BUDI", "bank_account": "BANK-BUDI"})
	refused := func(c client, method, path string) {
		t.Helper()
		res := c.send(method, path, nil, obj{})
		if res.Code != 500 || strings.Contains(res.Body.String(), "ID-") || strings.Contains(res.Body.String(), "BANK-") {
			t.Fatalf("%s %s: got %d %s", method, path, res.Code, res.Body)
		}
	}

	const swapPeople = `UPDATE employee_private p SET bank_account = o.bank_account FROM employee_private o WHERE o.id <> p.id`
	tn.exec(tn.company, swapPeople)
	for _, id := range []string{ani, budi} {
		refused(tn.client, "GET", path+id+"/private")
		refused(tn.client, "PATCH", path+id+"/private")
	}
	tn.exec(tn.company, swapPeople)
	const swapColumns = `UPDATE employee_private SET id_number = bank_account, bank_account = id_number`
	tn.exec(tn.company, swapColumns)
	refused(tn.client, "GET", path+ani+"/private")
	tn.exec(tn.company, swapColumns)
	if got := tn.call(200, "GET", path+ani+"/private", nil); got["id_number"] != "ID-ANI" || got["bank_account"] != "BANK-ANI" {
		t.Fatalf("back in place, but got %v", got)
	}

	// The same record id in another tenant, so only the tenant differs.
	salaries := "/v1/companies/" + tn.company + "/salaries"
	id := tn.call(201, "POST", salaries, obj{"amount": 1, "account_number": "BANK-SALARY"})["id"].(string)
	if got := tn.call(200, "GET", salaries, nil)["data"].([]any)[0].(obj); got["account_number"] != "BANK-SALARY" || got["note"] != nil {
		t.Fatalf("wrong list: %v", got)
	}
	var sealed []byte
	err := db.With(t.Context(), owner, db.Tenant, tn.id, func(tx pgx.Tx) error {
		if err := db.EnterCompany(t.Context(), tx, tn.company); err != nil {
			return err
		}
		return tx.QueryRow(t.Context(), `DELETE FROM fake_salaries WHERE id = $1 RETURNING account_number`, id).Scan(&sealed)
	})
	if err != nil {
		t.Fatal(err)
	}
	b := newTenant(t)
	b.enable(b.company, "base", "extra")
	b.enableMFA()
	b.exec(b.company, `INSERT INTO fake_salaries (id, tenant_id, company_id, amount, account_number) VALUES ($1, $2, $3, 1, $4)`,
		id, b.id, b.company, sealed)
	refused(b.client, "GET", "/v1/companies/"+b.company+"/salaries/"+id)
	refused(b.client, "GET", "/v1/companies/"+b.company+"/salaries")

	if text := logged.String(); !strings.Contains(text, "open employee_private:bank_account:") ||
		strings.Contains(text, "ID-") || strings.Contains(text, "BANK-") || strings.Contains(text, fmt.Sprintf("%x", sealed)) {
		t.Fatalf("wrong log: %s", text)
	}
}

// Code that goes around crud.Store gets an error, never an unbound or readable value.
func TestSecretTextNeedsAStore(t *testing.T) {
	text := secret.Text("private")
	for _, sql := range []string{`SELECT $1::bytea`, `SELECT $1::text`} {
		for _, arg := range []any{text, &text} {
			var out []byte
			if err := app.QueryRow(t.Context(), sql, arg).Scan(&out); err == nil {
				t.Fatalf("%s wrote %T as %q", sql, arg, out)
			}
		}
	}
	for _, sql := range []string{`SELECT 'x'::bytea`, `SELECT 'x'::text`} {
		var direct secret.Text
		var pointer *secret.Text
		if app.QueryRow(t.Context(), sql).Scan(&direct) == nil || app.QueryRow(t.Context(), sql).Scan(&pointer) == nil {
			t.Fatalf("%s was read without a place", sql)
		}
	}
}

// Within one company an ID number belongs to one employee, however it is typed.
func TestDuplicateIDNumbers(t *testing.T) {
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(previous)

	const number, notation, fullWidth = "3171-0101 01ab", " 3171.0101/01AB", "３１７１０１０１０１ａｂ"
	tn, stranger := newTenant(t), newTenant(t)
	other := tn.call(201, "POST", "/v1/companies", obj{"code": "OTHER", "name": "Other"})["id"].(string)
	tn.enable(other, "employees")
	tn.enableMFA()
	stranger.enableMFA()
	private := func(tn tenant, company, branch, name string) string {
		return "/v1/companies/" + company + "/employees/" + tn.staff(company, branch, name, nil) + "/private"
	}
	jkt := tn.branch(tn.company, "JKT")
	ani, budi, citra := private(tn, tn.company, jkt, "Ani"), private(tn, tn.company, jkt, "Budi"), private(tn, tn.company, jkt, "Citra")
	seen := &bytes.Buffer{} // every answer that should not show the number
	refused := func(method, path, typed string) {
		t.Helper()
		body := tn.call(409, method, path, obj{"id_number": typed})
		e := body["error"].(obj)
		if fields, _ := e["fields"].(obj); e["code"] != "duplicate" || len(fields) != 1 || fields["id_number"] == nil {
			t.Fatalf("wrong error: %v", e)
		}
		json.NewEncoder(seen).Encode(body)
	}

	if got := tn.call(201, "POST", ani, obj{"id_number": number, "bank_account": "SHARED"}); got["id_number"] != number {
		t.Fatalf("the number must stay as typed: %v", got)
	}
	for _, typed := range []string{number, notation, fullWidth} {
		refused("POST", budi, typed)
	}
	tn.call(201, "POST", budi, obj{"id_number": nil, "bank_account": "SHARED"})
	tn.call(201, "POST", citra, obj{"bank_account": "SHARED"})
	for _, typed := range []string{number, notation, fullWidth} {
		refused("PATCH", budi, typed)
	}
	// Private data that is already there is another error.
	if e := tn.call(409, "POST", ani, obj{"id_number": number})["error"].(obj); e["code"] != "duplicate" || e["fields"] != nil {
		t.Fatalf("wrong error: %v", e)
	}
	for _, method := range []string{"POST", "PATCH"} {
		tn.wantInvalid("id_number", method, budi, obj{"id_number": "- . /"})
	}

	// The check follows every change of the number, and only of the number.
	tn.call(200, "PATCH", ani, obj{"bank_account": "NEW"})
	refused("PATCH", budi, number)
	tn.call(200, "PATCH", ani, obj{"id_number": notation})
	tn.call(200, "PATCH", ani, obj{"id_number": "OTHER-1"})
	refused("PATCH", budi, "other1")
	tn.call(200, "PATCH", budi, obj{"id_number": number})
	refused("PATCH", ani, number)
	tn.call(200, "PATCH", budi, obj{"id_number": nil})
	tn.call(200, "PATCH", ani, obj{"id_number": number})
	tn.call(204, "DELETE", ani, nil)
	tn.call(200, "PATCH", budi, obj{"id_number": number})

	// The same person elsewhere, with a hash that does not show it is the same number.
	abroad := private(tn, other, tn.branch(other, "SBY"), "Budi")
	tn.call(201, "POST", abroad, obj{"id_number": number})
	foreign := private(stranger, stranger.company, stranger.branch(stranger.company, "JKT"), "Budi")
	stranger.call(201, "POST", foreign, obj{"id_number": number})
	hashOf := func(tn tenant, company string) (hash []byte) {
		t.Helper()
		err := db.With(t.Context(), owner, db.Tenant, tn.id, func(tx pgx.Tx) error {
			if err := db.EnterCompany(t.Context(), tx, company); err != nil {
				return err
			}
			return tx.QueryRow(t.Context(), `SELECT id_number_hash FROM employee_private WHERE id_number_hash IS NOT NULL`).Scan(&hash)
		})
		if err != nil {
			t.Fatal(err)
		}
		return hash
	}
	hash, second, third := hashOf(tn, tn.company), hashOf(tn, other), hashOf(stranger, stranger.company)
	if len(hash) != 32 || bytes.Equal(hash, second) || bytes.Equal(hash, third) || bytes.Equal(second, third) {
		t.Fatalf("want three different hashes, got %x %x %x", hash, second, third)
	}

	// The database keeps the number and its hash together, and does not show the hash in its errors.
	for sql, code := range map[string]string{
		`UPDATE employee_private SET id_number = NULL WHERE id_number IS NOT NULL`:      "23514",
		`UPDATE employee_private SET id_number_hash = NULL WHERE id_number IS NOT NULL`: "23514",
		`UPDATE employee_private SET id_number = 'x' WHERE id_number IS NULL`:           "23514",
		`UPDATE employee_private SET id_number_hash = 'x' WHERE id_number IS NULL`:      "23514",
		`UPDATE employee_private SET id_number = 'x', id_number_hash =
			(SELECT id_number_hash FROM employee_private WHERE id_number IS NOT NULL) WHERE id_number IS NULL`: "23505",
	} {
		err := db.With(t.Context(), app, db.Tenant, tn.id, func(tx pgx.Tx) error {
			if err := db.EnterCompany(t.Context(), tx, tn.company); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), sql)
			return err
		})
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != code || pgErr.Detail != "" {
			t.Errorf("%s: want SQLSTATE %s without detail, got %#v", sql, code, err)
		}
	}

	// Two at once: one wins, the other gets a clear answer.
	for i := range 20 {
		answers := make(chan *httptest.ResponseRecorder, 2)
		for _, path := range []string{private(tn, tn.company, jkt, "A"), private(tn, tn.company, jkt, "B")} {
			go func() { answers <- tn.send("POST", path, nil, obj{"id_number": fmt.Sprint("TWIN-", i)}) }()
		}
		a, b := <-answers, <-answers
		if a.Code != 201 {
			a, b = b, a
		}
		if a.Code != 201 || b.Code != 409 || !strings.Contains(b.Body.String(), `"duplicate"`) {
			t.Fatalf("want 201 and 409 duplicate, got %d %s and %d %s", a.Code, a.Body, b.Code, b.Body)
		}
	}

	// Neither hash nor number leaks; an answer with the record itself shows the number, never the hash.
	json.NewEncoder(seen).Encode([]any{
		tn.call(200, "GET", "/v1/audit-log?limit=200", nil), tn.call(200, "GET", "/v1/companies/"+tn.company+"/employees", nil)})
	seen.Write(logged.Bytes())
	record, _ := json.Marshal(tn.call(200, "GET", budi, nil))
	for _, hidden := range []string{"id_number_hash", fmt.Sprintf("%x", hash), base64.StdEncoding.EncodeToString(hash)} {
		if strings.Contains(seen.String()+string(record), hidden) {
			t.Errorf("%s is visible", hidden)
		}
	}
	for _, typed := range []string{number, notation, fullWidth, "3171010101AB"} {
		if strings.Contains(seen.String(), typed) {
			t.Errorf("%s is visible", typed)
		}
	}
}

// Who may only create private data cannot use refused requests to find out which numbers exist.
func TestIDNumbersCannotBeProbed(t *testing.T) {
	tn := newTenant(t)
	tn.enableMFA()
	other := tn.call(201, "POST", "/v1/companies", obj{"code": "OTHER", "name": "Other"})["id"].(string)
	jkt := tn.branch(tn.company, "JKT")
	private := func(employee string) string {
		return "/v1/companies/" + tn.company + "/employees/" + employee + "/private"
	}
	ani, budi := tn.staff(tn.company, jkt, "Ani", nil), tn.staff(tn.company, jkt, "Budi", nil)
	elsewhere := tn.staff(other, tn.branch(other, "SBY"), "Citra", nil)
	tn.call(201, "POST", private(ani), obj{"id_number": "USED-1"})
	tn.call(201, "POST", private(budi), obj{"id_number": "BUDI-1"})
	clerk, _ := tn.user("clerk", tn.role("Clerk", "sensitive.employee_private.create"), tn.company)
	clerk.enableMFA()

	probe := func(employee, number string) string {
		res := clerk.send("POST", private(employee), nil, obj{"id_number": number})
		return fmt.Sprint(res.Code, " ", res.Body)
	}
	unknown := probe(tn.id, "FREE-1") // no employee has the tenant's id
	if !strings.HasPrefix(unknown, "422 ") || !strings.Contains(unknown, `"invalid_reference"`) {
		t.Fatalf("wrong answer: %s", unknown)
	}
	for _, got := range []string{probe(tn.id, "USED-1"), probe(elsewhere, "FREE-1"), probe(elsewhere, "USED-1")} {
		if got != unknown {
			t.Errorf("want %s, got %s", unknown, got)
		}
	}
	taken := probe(budi, "FREE-1")
	if !strings.HasPrefix(taken, "409 ") || !strings.Contains(taken, `"duplicate"`) || strings.Contains(taken, "fields") {
		t.Fatalf("wrong answer: %s", taken)
	}
	if got := probe(budi, "USED-1"); got != taken {
		t.Errorf("want %s, got %s", taken, got)
	}
}
