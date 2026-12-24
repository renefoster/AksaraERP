package employees

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"erp/internal/ledger"
	"erp/internal/shared/api"
	"erp/internal/shared/crud"
)

// Contract is one term of employment. An extension is a contract of its own.
type Contract struct {
	ID string `json:"id" db:"id"`
	ContractInput
	CreatedAt time.Time `json:"created_at" db:"created_at"`
	UpdatedAt time.Time `json:"updated_at" db:"updated_at"`
}

type ContractInput struct {
	EmployeeID string  `json:"employee_id" db:"employee_id"`
	Kind       string  `json:"kind" db:"kind"`
	StartDate  string  `json:"start_date" db:"start_date"`
	EndDate    *string `json:"end_date" db:"end_date"`
	ExtendsID  *string `json:"extends_id" db:"extends_id"`
	EndedOn    *string `json:"ended_on" db:"ended_on"` // the last day, when it ended early
	EndReason  *string `json:"end_reason" db:"end_reason"`
}

const fixedTerm = "fixed_term"

// endReasons is a fixed list, because free text would put private details in the audit log.
// The table has the same list.
var endReasons = []string{"resigned", "mutual_agreement", "dismissed", "deceased", "other"}

func (in *ContractInput) Validate() error {
	f := api.Fields{}
	var ok bool
	in.EmployeeID, ok = api.ParseID(in.EmployeeID)
	f.Check(ok, "employee_id", "must be the id of an employee")
	f.Check(in.Kind == "permanent" || in.Kind == fixedTerm, "kind", "must be permanent or fixed_term")
	_, ok = ledger.ParseDate(in.StartDate)
	f.Check(ok, "start_date", "must be a date, YYYY-MM-DD")
	f.Check(in.Kind != fixedTerm || in.EndDate != nil, "end_date", "a fixed-term contract needs an end date")
	f.Check(in.Kind != "permanent" || in.EndDate == nil, "end_date", "a permanent contract has no end date")
	if in.EndDate != nil {
		_, ok := ledger.ParseDate(*in.EndDate)
		f.Check(ok && *in.EndDate >= in.StartDate, "end_date", "must be a date on or after start_date")
	}
	if in.ExtendsID != nil {
		*in.ExtendsID, ok = api.ParseID(*in.ExtendsID)
		f.Check(ok, "extends_id", "must be the id of a contract, or null")
		f.Check(in.Kind == fixedTerm, "extends_id", "only a fixed-term contract can be an extension")
	}
	if in.EndedOn != nil {
		_, ok := ledger.ParseDate(*in.EndedOn)
		f.Check(ok && *in.EndedOn >= in.StartDate && (in.EndDate == nil || *in.EndedOn <= *in.EndDate),
			"ended_on", "must be a date within the contract")
	}
	f.Check(in.EndReason == nil || slices.Contains(endReasons, *in.EndReason), "end_reason", "must be "+strings.Join(endReasons, ", ")+" or null")
	f.Check((in.EndedOn == nil) == (in.EndReason == nil), "end_reason", "ended_on and end_reason go together")
	return f.Err()
}

var contracts = &crud.Store[Contract, ContractInput, *ContractInput]{
	Entity: "employment_contract", Table: "employment_contracts", CompanyScoped: true,
	Order: "start_date", Filters: []string{"employee_id", "kind"},
	OnCreate: func(c *api.Ctx, in ContractInput) error {
		if err := in.Validate(); err != nil { // the store validates only after OnCreate
			return err
		}
		return checkTerm(c, in)
	},
	OnUpdate: func(c *api.Ctx, old, new ContractInput) error {
		f := api.Fields{}
		const fixed = "cannot change; make another contract instead"
		f.Check(old.EmployeeID == new.EmployeeID, "employee_id", fixed)
		f.Check(old.Kind == new.Kind, "kind", fixed)
		f.Check(old.ExtendsID == nil && new.ExtendsID == nil ||
			old.ExtendsID != nil && new.ExtendsID != nil && *old.ExtendsID == *new.ExtendsID, "extends_id", fixed)
		if err := f.Err(); err != nil {
			return err
		}
		id, err := c.ID()
		if err != nil {
			return err
		}
		var extended bool
		err = c.Tx.QueryRow(c, `SELECT EXISTS (SELECT 1 FROM employment_contracts WHERE employee_id = $1 AND extends_id = $2)`,
			old.EmployeeID, id).Scan(&extended)
		if err != nil {
			return err
		}
		if extended {
			return api.Conflict("in_use", "this contract has an extension and cannot be changed")
		}
		return checkTerm(c, new)
	},
}

// checkTerm checks an extension against the contract it extends. The database refuses an
// overlap, a second extension and a contract of someone else.
func checkTerm(c *api.Ctx, in ContractInput) error {
	if in.ExtendsID != nil {
		var kind, next string
		var ended bool
		err := c.Tx.QueryRow(c, `
			SELECT kind, coalesce((end_date + 1)::text, ''), ended_on IS NOT NULL
			FROM employment_contracts WHERE id = $1 FOR UPDATE`, *in.ExtendsID).Scan(&kind, &next, &ended)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) { // the foreign key refuses an unknown one
			return err
		}
		if err == nil {
			f := api.Fields{}
			ok := kind == fixedTerm && !ended
			f.Check(ok, "extends_id", "must be a fixed-term contract that did not end early")
			f.Check(!ok || in.StartDate == next, "start_date", "an extension starts the day after the contract it extends ends")
			if err := f.Err(); err != nil {
				return err
			}
		}
	}
	// One change per employee at a time: without it two overlapping inserts can wait for each
	// other, and the loser gets 503 instead of 409.
	_, err := c.Tx.Exec(c, `SELECT 1 FROM employees WHERE id = $1 FOR UPDATE`, in.EmployeeID)
	return err
}

// limits are the legal limits of fixed-term contracts, newest first, for contracts that start
// on or after from. They are the same for every tenant. UU 27/2026, art. 82.
var limits = []struct {
	from           string
	firstYears     int
	extensions     int
	extensionYears int
}{
	{"2026-10-28", 2, 2, 1},
}

// warnings compares a contract with the law; extension is 0 for a first term, else 1, 2, ...
// The agreed term counts, also when the contract ended early.
func warnings(in ContractInput, extension int) []string {
	out := []string{}
	if in.Kind != fixedTerm {
		return out
	}
	for _, l := range limits {
		if in.StartDate < l.from {
			continue
		}
		years, code := l.firstYears, "term_too_long"
		if extension > 0 {
			years, code = l.extensionYears, "extension_too_long"
		}
		// The day before the anniversary; 1 March stands in for a 29 February that does not exist.
		start, _ := ledger.ParseDate(in.StartDate)
		if *in.EndDate > start.AddDate(years, 0, -1).Format(time.DateOnly) {
			out = append(out, code)
		}
		if extension > l.extensions {
			out = append(out, "too_many_extensions")
		}
		break
	}
	return out
}

// warned is what clients see. The warnings stay out of Contract, so the audit log has only
// what was stored.
type warned struct {
	Contract
	Warnings []string `json:"warnings"`
}

func warn(c *api.Ctx, list ...Contract) ([]warned, error) {
	most := 0 // one extension more than this is too many under every law, so counting stops there
	for _, l := range limits {
		most = max(most, l.extensions)
	}
	ids := make([]string, len(list))
	for i, k := range list {
		ids[i] = k.ID
	}
	rows, err := c.Tx.Query(c, `
		WITH RECURSIVE chain AS (
			SELECT id, extends_id, 1 AS n FROM employment_contracts WHERE id = ANY ($1::uuid[]) AND extends_id IS NOT NULL
			UNION ALL
			SELECT chain.id, k.extends_id, n + 1 FROM chain JOIN employment_contracts k ON k.id = chain.extends_id
			WHERE k.extends_id IS NOT NULL AND n <= $2)
		SELECT id::text, max(n) FROM chain GROUP BY id`, ids, most)
	if err != nil {
		return nil, err
	}
	extension := map[string]int{}
	var id string
	var n int
	if _, err := pgx.ForEachRow(rows, []any{&id, &n}, func() error { extension[id] = n; return nil }); err != nil {
		return nil, err
	}
	out := make([]warned, len(list))
	for i, k := range list {
		out[i] = warned{k, warnings(k.ContractInput, extension[k.ID])}
	}
	return out, nil
}

func listContracts(c *api.Ctx) (any, error) {
	var conds []crud.Cond
	if day := c.Request.URL.Query().Get("ending_before"); day != "" {
		_, ok := ledger.ParseDate(day)
		f := api.Fields{}
		f.Check(ok, "ending_before", "must be a date, YYYY-MM-DD")
		if err := f.Err(); err != nil {
			return nil, err
		}
		conds = append(conds, crud.Cond{SQL: `end_date < ?::date AND ended_on IS NULL AND NOT EXISTS (
			SELECT 1 FROM employment_contracts x
			WHERE x.employee_id = employment_contracts.employee_id AND x.extends_id = employment_contracts.id)`, Arg: day})
	}
	page, err := contracts.List(c, conds...)
	if err != nil {
		return nil, err
	}
	data, err := warn(c, page.Data...)
	return crud.List[warned]{Data: data, Total: page.Total}, err
}

func registerContracts(r *api.Router) {
	// Not contracts.Register: the answers also have warnings.
	const path = "/v1/companies/{company}/employment-contracts"
	add := func(method, path, verb string, status int, do func(c *api.Ctx) (any, error)) {
		r.Handle(api.Route{Method: method, Path: path, Permission: contracts.Entity + "." + verb,
			Scope: api.Company, Status: status, Do: do})
	}
	answer := func(c *api.Ctx, k *Contract, err error) (any, error) {
		if err != nil {
			return nil, err
		}
		out, err := warn(c, *k)
		if err != nil {
			return nil, err
		}
		return out[0], nil
	}
	byID := func(do func(c *api.Ctx, id string) (*Contract, error)) func(c *api.Ctx) (any, error) {
		return func(c *api.Ctx) (any, error) {
			id, err := c.ID()
			if err != nil {
				return nil, err
			}
			k, err := do(c, id)
			return answer(c, k, err)
		}
	}
	add("GET", path, "read", 0, listContracts)
	add("POST", path, "create", http.StatusCreated, func(c *api.Ctx) (any, error) {
		k, err := contracts.CreateFromBody(c)
		return answer(c, k, err)
	})
	add("GET", path+"/{id}", "read", 0, byID(contracts.Get))
	add("PATCH", path+"/{id}", "update", 0, byID(contracts.UpdateFromBody))
	add("DELETE", path+"/{id}", "delete", 0, func(c *api.Ctx) (any, error) {
		id, err := c.ID()
		if err != nil {
			return nil, err
		}
		return nil, contracts.Delete(c, id)
	})
}
