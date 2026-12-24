package server_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"erp/internal/db"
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
	tn.exec(tn.company, `INSERT INTO employment_contracts (tenant_id, company_id, employee_id, start_date, contract_type)
		VALUES ($1, $2, $3, '2026-01-01', 'permanent')`, tn.id, tn.company, id)
	clerk.wantError(409, "in_use", "DELETE", item, nil)
	tn.wantRows("employment_contracts", 1)
	tn.exec(tn.company, `DELETE FROM employment_contracts`)
	clerk.call(204, "DELETE", item, nil)
}
