// Package employees is the basic module Employee Management: the private data and the
// employment contracts of the core's employees.
package employees

import (
	"net/http"
	"strings"
	"time"

	"erp/internal/db"
	"erp/internal/employee"
	"erp/internal/platform"
	"erp/internal/shared/api"
	"erp/internal/shared/crud"
	"erp/internal/shared/secret"
)

var Plugin = platform.Plugin{Key: "employees", Name: "Employee Management", Standard: true, Register: register}

// Private is one-to-one with an employee and has the employee's id.
type Private struct {
	ID string `json:"id" db:"id"`
	PrivateInput
	CreatedAt time.Time `json:"created_at" db:"created_at"`
	UpdatedAt time.Time `json:"updated_at" db:"updated_at"`
}

type PrivateInput struct {
	IDNumber    *secret.Text `json:"id_number" db:"id_number"`
	BankAccount *secret.Text `json:"bank_account" db:"bank_account"`
}

func (in *PrivateInput) Validate() error {
	f := api.Fields{}
	check := func(v *secret.Text, field string) {
		if v != nil {
			*v = secret.Text(strings.TrimSpace(string(*v)))
			f.Check(*v != "" && len(*v) <= 100, field, "must be 1 to 100 characters or null")
		}
	}
	check(in.IDNumber, "id_number")
	check(in.BankAccount, "bank_account")
	return f.Err()
}

var private = &crud.Store[Private, PrivateInput, *PrivateInput]{
	Entity: employee.PrivateEntity, Table: "employee_private", CompanyScoped: true,
}

func register(r *api.Router) {
	// Not private.Register: there is no list, and the id in the path is the employee's.
	add := func(method, verb string, status int, do func(c *api.Ctx, id string) (any, error)) {
		r.Handle(api.Route{Method: method, Path: "/v1/companies/{company}/employees/{id}/private",
			Permission: private.Entity + "." + verb, Scope: api.Company, Status: status,
			Do: func(c *api.Ctx) (any, error) {
				id, err := c.ID()
				if err != nil {
					return nil, err
				}
				return do(c, id)
			}})
	}
	add("GET", "read", 0, func(c *api.Ctx, id string) (any, error) { return private.Get(c, id) })
	add("POST", "create", http.StatusCreated, func(c *api.Ctx, id string) (any, error) {
		var in PrivateInput
		if err := c.Decode(&in); err != nil {
			return nil, err
		}
		return private.Create(c, in, map[string]any{"id": id})
	})
	add("PATCH", "update", 0, func(c *api.Ctx, id string) (any, error) {
		if err := c.Require(private.Entity + ".read"); err != nil { // the answer is the whole record
			return nil, err
		}
		return private.UpdateFromBody(c, id)
	})
	add("DELETE", "delete", 0, func(c *api.Ctx, id string) (any, error) { return nil, private.Delete(c, id) })

	r.Handle(api.Route{Method: "GET", Path: "/v1/my/employees/{id}/private", Scope: api.Member, NeedsMFA: true,
		CompanyOf: ownCompany,
		Do:        func(c *api.Ctx) (any, error) { return private.Get(c, c.Request.PathValue("id")) }})

	registerContracts(r)
}

// ownCompany returns the company of employee {id} if that is the caller, else not found.
func ownCompany(c *api.Ctx) (company string, err error) {
	id, err := c.ID()
	if err != nil {
		return "", err
	}
	if err := db.OpenCompanies(c, c.Tx); err != nil {
		return "", err
	}
	err = c.Tx.QueryRow(c, `SELECT company_id::text FROM employees WHERE id = $1 AND member_id = $2`,
		id, c.User.MemberID).Scan(&company)
	return company, err
}
