// Package employee holds the employee basics that every module may use. Private data
// belongs to the Employee Management plugin and never appears here.
package employee

import (
	"strings"
	"time"

	"erp/internal/db"
	"erp/internal/shared/api"
	"erp/internal/shared/crud"
)

// PrivateEntity names the private data of an employee, which the plugin employees stores.
// It is defined here because linking a login to an employee opens that data to the person.
const PrivateEntity = "sensitive.employee_private"

type Employee struct {
	ID        string `json:"id" db:"id"`
	CompanyID string `json:"company_id" db:"company_id"`
	EmployeeInput
	CreatedAt time.Time `json:"created_at" db:"created_at"`
	UpdatedAt time.Time `json:"updated_at" db:"updated_at"`
}

type EmployeeInput struct {
	Name     string `json:"name" db:"name"`
	Position string `json:"position" db:"position"`
	BranchID string `json:"branch_id" db:"branch_id"`
	Status   string `json:"status" db:"status"`
	// MemberID is the person's login, ManagerID the direct manager; they decide who sees /v1/my.
	MemberID  *string `json:"member_id" db:"member_id"`
	ManagerID *string `json:"manager_id" db:"manager_id"`
}

func (in *EmployeeInput) Validate() error {
	in.Name, in.Position = strings.TrimSpace(in.Name), strings.TrimSpace(in.Position)
	f := api.Fields{}
	f.Check(in.Name != "" && len(in.Name) <= 200, "name", "must be 1 to 200 characters")
	f.Check(in.Position != "" && len(in.Position) <= 200, "position", "must be 1 to 200 characters")
	_, ok := api.ParseID(in.BranchID)
	f.Check(ok, "branch_id", "must be the id of a branch")
	f.Check(in.Status == "active" || in.Status == "inactive", "status", "must be active or inactive")
	if in.MemberID != nil {
		_, ok := api.ParseID(*in.MemberID)
		f.Check(ok, "member_id", "must be the id of a member, or null")
	}
	if in.ManagerID != nil {
		_, ok := api.ParseID(*in.ManagerID)
		f.Check(ok, "manager_id", "must be the id of an employee, or null")
	}
	return f.Err()
}

// checkLink lets only someone who may read the private data give a login access to it, also
// while there is no such data yet: it may come later. Unlinking gives nothing away.
func checkLink(c *api.Ctx, old, new *string) error {
	if new == nil {
		return nil
	}
	if id, _ := api.ParseID(*new); old != nil && id == *old {
		return nil
	}
	return c.Require(PrivateEntity + ".read")
}

func Register(r *api.Router) {
	employees := &crud.Store[Employee, EmployeeInput, *EmployeeInput]{
		Entity: "employee", Table: "employees", Order: "name",
		Search: []string{"name", "position"}, Filters: []string{"status", "branch_id", "manager_id"},
		Defaults: EmployeeInput{Status: "active"},
		OnCreate: func(c *api.Ctx, in EmployeeInput) error { return checkLink(c, nil, in.MemberID) },
		OnUpdate: func(c *api.Ctx, old, new EmployeeInput) error { return checkLink(c, old.MemberID, new.MemberID) },
	}
	everyCompany := *employees // a copy, because Register limits the store to one company
	employees.Register(r, "/v1/companies/{company}/employees", api.Route{Scope: api.Company})

	// No permission: the condition on the caller's membership is the access rule.
	my := func(path, cond string) {
		r.Handle(api.Route{Method: "GET", Path: path, Scope: api.Member, Do: func(c *api.Ctx) (any, error) {
			if err := db.OpenCompanies(c, c.Tx); err != nil {
				return nil, err
			}
			return everyCompany.List(c, crud.Cond{SQL: cond, Arg: c.User.MemberID})
		}})
	}
	my("/v1/my/employees", "member_id = ?")
	my("/v1/my/team", "manager_id IN (SELECT id FROM employees WHERE member_id = ? AND status = 'active')")
}
