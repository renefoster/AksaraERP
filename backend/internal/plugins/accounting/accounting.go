// Package accounting is the basic module on top of the journal engine: accounts, manual
// journals, closing and reports. Rules: docs/ACCOUNTING.md.
package accounting

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"erp/internal/ledger"
	"erp/internal/platform"
	"erp/internal/shared/api"
	"erp/internal/shared/crud"
)

var Plugin = platform.Plugin{Key: "accounting", Name: "Accounting", Standard: true, Register: register}

const path = "/v1/companies/{company}/accounting"

type Account struct {
	ID string `json:"id" db:"id"`
	AccountInput
	Role      *string   `json:"role" db:"role"`
	CreatedAt time.Time `json:"created_at" db:"created_at"`
	UpdatedAt time.Time `json:"updated_at" db:"updated_at"`
}

type AccountInput struct {
	Code     string  `json:"code" db:"code"`
	Name     string  `json:"name" db:"name"`
	Category string  `json:"category" db:"category"`
	Heading  bool    `json:"heading" db:"heading"`     // groups other accounts, never posted to
	ParentID *string `json:"parent_id" db:"parent_id"` // a heading of the same category
	CashFlow *string `json:"cash_flow" db:"cash_flow"` // part of the cash flow statement; null follows the heading above, then the category
	Active   bool    `json:"active" db:"active"`
}

func (in *AccountInput) Validate() error {
	in.Code, in.Name = strings.ToUpper(strings.TrimSpace(in.Code)), strings.TrimSpace(in.Name)
	f := api.Fields{}
	f.Check(in.Code != "" && len(in.Code) <= 20, "code", "must be 1 to 20 characters")
	f.Check(in.Name != "" && len(in.Name) <= 200, "name", "must be 1 to 200 characters")
	f.Check(slices.Contains(categories, in.Category), "category", "must be one of "+strings.Join(categories, ", "))
	f.Check(in.CashFlow == nil || slices.Contains([]string{"cash", "operating", "investing", "financing"}, *in.CashFlow),
		"cash_flow", "must be cash, operating, investing, financing or null")
	return f.Err()
}

var accounts = &crud.Store[Account, AccountInput, *AccountInput]{
	Entity: "ledger_account", Table: "ledger_accounts", Order: "code",
	Search: []string{"code", "name"}, Filters: []string{"category", "role", "active", "heading", "parent_id"},
	Defaults: AccountInput{Active: true},
	OnUpdate: func(old, new AccountInput) error {
		f := api.Fields{}
		f.Check(old.Category == new.Category, "category", "cannot change; create another account instead")
		f.Check(old.Heading == new.Heading, "heading", "cannot change; create another account instead")
		return f.Err()
	},
	OnDelete: func(old Account) error {
		if old.Role != nil {
			return api.Conflict("in_use", "modules post to this account as "+*old.Role+"; give the role to another account first")
		}
		return nil
	},
}

type CostCenter struct {
	ID string `json:"id" db:"id"`
	CostCenterInput
	CreatedAt time.Time `json:"created_at" db:"created_at"`
	UpdatedAt time.Time `json:"updated_at" db:"updated_at"`
}

type CostCenterInput struct {
	Code   string `json:"code" db:"code"`
	Name   string `json:"name" db:"name"`
	Active bool   `json:"active" db:"active"`
}

func (in *CostCenterInput) Validate() error {
	in.Code, in.Name = strings.ToUpper(strings.TrimSpace(in.Code)), strings.TrimSpace(in.Name)
	f := api.Fields{}
	f.Check(in.Code != "" && len(in.Code) <= 20, "code", "must be 1 to 20 characters")
	f.Check(in.Name != "" && len(in.Name) <= 200, "name", "must be 1 to 200 characters")
	return f.Err()
}

var costCenters = &crud.Store[CostCenter, CostCenterInput, *CostCenterInput]{
	Entity: "cost_center", Table: "cost_centers", Order: "code", Search: []string{"code", "name"}, Filters: []string{"active"},
	Defaults: CostCenterInput{Active: true},
}

func register(r *api.Router) {
	accounts.Register(r, path+"/accounts", api.Route{Scope: api.Company})
	costCenters.Register(r, path+"/cost-centers", api.Route{Scope: api.Company})
	drafts.Register(r, path+"/journal-drafts", api.Route{Scope: api.Company})
	recurring.Register(r, path+"/recurring-journals", api.Route{Scope: api.Company})
	api.Daily.Later(r, makeRecurringDrafts)
	add := func(method, p, permission string, do func(*api.Ctx) (any, error)) {
		r.Handle(api.Route{Method: method, Path: path + p, Permission: permission, Scope: api.Company, Do: do})
	}
	post := func(p, permission string, do func(*api.Ctx) (any, error)) {
		r.Handle(api.Route{Method: "POST", Path: path + p, Permission: permission, Scope: api.Company,
			NeedsKey: true, Status: http.StatusCreated, Do: do})
	}
	add("PUT", "/roles/{role}", "ledger_account.update", setRole)

	add("GET", "/journals", "journal.read", listJournals)
	add("GET", "/journals/{id}", "journal.read", func(c *api.Ctx) (any, error) {
		id, err := c.ID()
		if err != nil {
			return nil, err
		}
		return ledger.Get(c, id)
	})
	post("/journals", "journal.post", postJournal)
	post("/journal-drafts/{id}/post", "journal.post", postDraft)
	post("/journals/{id}/reverse", "journal.reverse", reverseJournal)

	add("GET", "/settings", "accounting_settings.read", func(c *api.Ctx) (any, error) { return getSettings(c, "") })
	add("PATCH", "/settings", "accounting_settings.update", updateSettings)
	add("POST", "/close", "accounting_period.close", closePeriod)
	add("POST", "/reopen", "accounting_period.reopen", reopenPeriod)

	add("GET", "/reports/trial-balance", "accounting_report.read", report("trial-balance", trialBalance))
	add("GET", "/reports/general-ledger", "accounting_report.read", report("general-ledger", generalLedger))
	add("GET", "/reports/profit-loss", "accounting_report.read", report("profit-loss", profitLoss))
	add("GET", "/reports/balance-sheet", "accounting_report.read", report("balance-sheet", balanceSheet))
	add("GET", "/reports/cash-flow", "accounting_report.read", report("cash-flow", cashFlow))
	add("GET", "/reports/equity-changes", "accounting_report.read", report("equity-changes", equityChanges))
	add("GET", "/reports/budget", "accounting_report.read", report("budget", budgetReport))

	add("GET", "/budgets", "budget.read", listBudgets)
	add("PUT", "/budgets", "budget.update", setBudgets)
}

// setRole gives a role to another account of the same category.
func setRole(c *api.Ctx) (any, error) {
	var in struct {
		AccountID string `json:"account_id"`
	}
	if err := c.Decode(&in); err != nil {
		return nil, err
	}
	id, ok := api.ParseID(in.AccountID)
	if !ok {
		return nil, api.NotFound()
	}
	role := c.Request.PathValue("role")
	var oldID string
	if err := c.Tx.QueryRow(c, `SELECT id::text FROM ledger_accounts WHERE company_id = $1 AND role = $2 FOR UPDATE`,
		c.CompanyID, role).Scan(&oldID); err != nil {
		return nil, err
	}
	old, err := accounts.Get(c, oldID)
	if err != nil {
		return nil, err
	}
	target, err := accounts.Get(c, id)
	if err != nil {
		return nil, err
	}
	switch {
	case id == oldID:
		return target, nil
	case target.Category != old.Category:
		return nil, api.Conflict("wrong_category", "the account must be of the category "+old.Category)
	case !target.Active || target.Heading:
		return nil, api.Conflict("account_unusable", "this account is inactive or a heading")
	case target.Role != nil:
		return nil, api.Conflict("has_role", "this account already has the role "+*target.Role)
	}
	if _, err := c.Tx.Exec(c, `UPDATE ledger_accounts SET role = NULL, updated_at = now() WHERE id = $1`, oldID); err != nil {
		return nil, err
	}
	if _, err := c.Tx.Exec(c, `UPDATE ledger_accounts SET role = $2, updated_at = now() WHERE id = $1`, id, role); err != nil {
		return nil, err
	}
	out, err := accounts.Get(c, id)
	if err != nil {
		return nil, err
	}
	return out, c.Audit("set_role", "ledger_account", id, map[string]string{"role": role, "account_id": oldID}, map[string]string{"role": role, "account_id": id})
}

func listJournals(c *api.Ctx) (any, error) {
	var conds []crud.Cond
	for name, sql := range map[string]string{"from": "date >= ?::date", "to": "date <= ?::date"} {
		if v := c.Request.URL.Query().Get(name); v != "" {
			if _, ok := ledger.ParseDate(v); !ok {
				return nil, api.BadRequest(name + " must be a date such as 2026-01-31")
			}
			conds = append(conds, crud.Cond{SQL: sql, Arg: v})
		}
	}
	return ledger.Journals.List(c, conds...)
}

func postJournal(c *api.Ctx) (any, error) {
	var in struct {
		Date        string        `json:"date"`
		Description string        `json:"description"`
		Lines       []ledger.Line `json:"lines"`
	}
	if err := c.Decode(&in); err != nil {
		return nil, err
	}
	return ledger.Post(c, ledger.Entry{Date: in.Date, Description: in.Description, Source: "manual", Lines: in.Lines})
}

func reverseJournal(c *api.Ctx) (any, error) {
	id, err := c.ID()
	if err != nil {
		return nil, err
	}
	var in struct {
		Date        string `json:"date"`
		Description string `json:"description"`
	}
	if err := c.Decode(&in); err != nil {
		return nil, err
	}
	return ledger.Reverse(c, id, "manual", in.Date, in.Description)
}

type settings struct {
	ClosedUntil      *string `json:"closed_until"`
	FiscalStartMonth int     `json:"fiscal_start_month"`
}

func getSettings(c *api.Ctx, lock string) (*settings, error) {
	s := &settings{}
	err := c.Tx.QueryRow(c, `SELECT closed_until::text, fiscal_start_month FROM ledger_settings WHERE company_id = $1 `+lock, c.CompanyID).
		Scan(&s.ClosedUntil, &s.FiscalStartMonth)
	return s, err
}

// changeSettings waits for postings that are still running, then saves what change did.
func changeSettings(c *api.Ctx, action string, change func(*settings) error) (any, error) {
	old, err := getSettings(c, "FOR UPDATE")
	if err != nil {
		return nil, err
	}
	s := *old
	if err := change(&s); err != nil {
		return nil, err
	}
	_, err = c.Tx.Exec(c, `UPDATE ledger_settings SET closed_until = $2::date, fiscal_start_month = $3 WHERE company_id = $1`,
		c.CompanyID, s.ClosedUntil, s.FiscalStartMonth)
	if err != nil {
		return nil, err
	}
	return s, c.Audit(action, "accounting_settings", c.CompanyID, old, s)
}

func updateSettings(c *api.Ctx) (any, error) {
	var in struct {
		FiscalStartMonth int `json:"fiscal_start_month"`
	}
	if err := c.Decode(&in); err != nil {
		return nil, err
	}
	return changeSettings(c, "update", func(s *settings) error {
		f := api.Fields{}
		f.Check(in.FiscalStartMonth >= 1 && in.FiscalStartMonth <= 12, "fiscal_start_month", "must be 1 to 12")
		s.FiscalStartMonth = in.FiscalStartMonth
		return f.Err()
	})
}

func closePeriod(c *api.Ctx) (any, error) {
	var in struct {
		Until string `json:"until"`
	}
	if err := c.Decode(&in); err != nil {
		return nil, err
	}
	return changeSettings(c, "close", func(s *settings) error {
		f := api.Fields{}
		until, ok := ledger.ParseDate(in.Until)
		// A day of slack, because the company can be ahead of UTC.
		f.Check(ok && until.Before(time.Now().Add(24*time.Hour)), "until", "must be a date that is not in the future")
		if err := f.Err(); err != nil {
			return err
		}
		if s.ClosedUntil != nil && in.Until < *s.ClosedUntil {
			return api.Conflict("period_closed", "the books are already closed until "+*s.ClosedUntil+"; reopen them instead")
		}
		s.ClosedUntil = &in.Until
		return nil
	})
}

// reopenPeriod moves the closing date back, or removes it when until is null.
func reopenPeriod(c *api.Ctx) (any, error) {
	var in struct {
		Until *string `json:"until"`
	}
	if err := c.Decode(&in); err != nil {
		return nil, err
	}
	return changeSettings(c, "reopen", func(s *settings) error {
		if in.Until != nil {
			_, ok := ledger.ParseDate(*in.Until)
			f := api.Fields{}
			f.Check(ok && s.ClosedUntil != nil && *in.Until <= *s.ClosedUntil, "until", "must be a date before the current closing date")
			if err := f.Err(); err != nil {
				return err
			}
		}
		s.ClosedUntil = in.Until
		return nil
	})
}
