// Package employee holds the employee basics that every module may use. Private data
// belongs to the Employee Management plugin and never appears here.
package employee

import (
	"strings"
	"time"

	"erp/internal/shared/api"
	"erp/internal/shared/crud"
)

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
}

func (in *EmployeeInput) Validate() error {
	in.Name, in.Position = strings.TrimSpace(in.Name), strings.TrimSpace(in.Position)
	f := api.Fields{}
	f.Check(in.Name != "" && len(in.Name) <= 200, "name", "must be 1 to 200 characters")
	f.Check(in.Position != "" && len(in.Position) <= 200, "position", "must be 1 to 200 characters")
	_, ok := api.ParseID(in.BranchID)
	f.Check(ok, "branch_id", "must be the id of a branch")
	f.Check(in.Status == "active" || in.Status == "inactive", "status", "must be active or inactive")
	return f.Err()
}

func Register(r *api.Router) {
	employees := &crud.Store[Employee, EmployeeInput, *EmployeeInput]{
		Entity: "employee", Table: "employees", Order: "name",
		Search: []string{"name", "position"}, Filters: []string{"status", "branch_id"},
		Defaults: EmployeeInput{Status: "active"},
	}
	employees.Register(r, "/v1/companies/{company}/employees", api.Route{Scope: api.Company})
}
