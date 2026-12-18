package accounting

import (
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"erp/internal/ledger"
	"erp/internal/shared/api"
	"erp/internal/shared/xlsx"
)

// Budget is the plan for one income or cost account in one month, for the whole company
// or for one cost center. Amounts are positive on the normal side of the account.
type Budget struct {
	AccountID    string          `json:"account_id"`
	CostCenterID *string         `json:"cost_center_id"`
	Month        string          `json:"month"` // YYYY-MM
	Amount       decimal.Decimal `json:"amount"`
}

func parseMonth(s string) (time.Time, bool) {
	t, err := time.Parse("2006-01", s)
	return t, err == nil && t.Year() >= 1900
}

// months reads from and to as months and returns the first and the last day.
func months(c *api.Ctx) (from, to string, err error) {
	q := c.Request.URL.Query()
	first, ok1 := parseMonth(q.Get("from"))
	last, ok2 := parseMonth(q.Get("to"))
	if !ok1 || !ok2 || first.After(last) {
		return "", "", api.BadRequest("from and to must be months such as 2026-01, in order")
	}
	return first.Format(time.DateOnly), last.AddDate(0, 1, -1).Format(time.DateOnly), nil
}

func listBudgets(c *api.Ctx) (any, error) {
	from, to, err := months(c)
	if err != nil {
		return nil, err
	}
	rows, err := c.Tx.Query(c, `
		SELECT b.account_id::text, b.cost_center_id::text, to_char(b.month, 'YYYY-MM'), b.amount
		FROM budgets b JOIN ledger_accounts a ON a.id = b.account_id
		WHERE b.company_id = $1 AND b.month BETWEEN $2::date AND $3::date ORDER BY a.code, b.cost_center_id NULLS FIRST, b.month`, c.CompanyID, from, to)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Budget])
	return map[string]any{"data": list}, err
}

// setBudgets saves the given cells and leaves the others. Zero removes a cell.
func setBudgets(c *api.Ctx) (any, error) {
	var in struct {
		Data []Budget `json:"data"`
	}
	if err := c.Decode(&in); err != nil {
		return nil, err
	}
	rows, err := c.Tx.Query(c, `SELECT id::text FROM ledger_accounts WHERE company_id = $1 AND NOT heading AND category = ANY($2)`,
		c.CompanyID, profitCategories)
	if err != nil {
		return nil, err
	}
	allowed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	f := api.Fields{}
	f.Check(len(in.Data) > 0 && len(in.Data) <= 5000, "data", "must be 1 to 5000 amounts")
	for i, b := range in.Data {
		at := fmt.Sprintf("data[%d]", i)
		_, ok := parseMonth(b.Month)
		f.Check(ok, at, "month must be a month such as 2026-01")
		f.Check(ledger.ValidAmount(b.Amount), at, "amount must be positive, with at most two decimals")
		id, _ := api.ParseID(b.AccountID)
		f.Check(slices.Contains(allowed, id), at, "the account must be an income or cost account, not a heading")
		if b.CostCenterID != nil {
			_, ok := api.ParseID(*b.CostCenterID)
			f.Check(ok, at, "cost_center_id must be an id or null")
		}
	}
	if err := f.Err(); err != nil {
		return nil, err
	}
	batch := &pgx.Batch{}
	for _, b := range in.Data {
		if b.Amount.IsZero() {
			batch.Queue(`DELETE FROM budgets WHERE company_id = $1 AND account_id = $2 AND cost_center_id IS NOT DISTINCT FROM $3::uuid AND month = $4::date`,
				c.CompanyID, b.AccountID, b.CostCenterID, b.Month+"-01")
			continue
		}
		batch.Queue(`INSERT INTO budgets (tenant_id, company_id, account_id, cost_center_id, month, amount) VALUES ($1, $2, $3, $4, $5::date, $6)
			ON CONFLICT (tenant_id, company_id, account_id, cost_center_id, month) DO UPDATE SET amount = excluded.amount`,
			c.User.TenantID, c.CompanyID, b.AccountID, b.CostCenterID, b.Month+"-01", b.Amount)
	}
	if err := c.Tx.SendBatch(c, batch).Close(); err != nil {
		return nil, err
	}
	return nil, c.Audit("set", "budget", c.CompanyID, nil, in.Data)
}

// budgetReport compares the plan with the books. Without a cost center it adds up the
// plans of all cost centers and the company-wide ones.
func budgetReport(c *api.Ctx) (any, []xlsx.Row, error) {
	from, to, err := months(c)
	if err != nil {
		return nil, nil, err
	}
	f, err := filterOf(c)
	if err != nil {
		return nil, nil, err
	}
	if f.branch != "" {
		return nil, nil, api.BadRequest("budgets have no branch; use cost_center_id")
	}
	actual, err := movements(c, from, to, f)
	if err != nil {
		return nil, nil, err
	}
	rows, err := c.Tx.Query(c, `
		SELECT a.id::text, a.code, a.name, a.category, a.parent_id::text, NULL::text, sum(CASE WHEN a.category = ANY($5) THEN b.amount ELSE -b.amount END)
		FROM budgets b JOIN ledger_accounts a ON a.id = b.account_id
		WHERE b.company_id = $1 AND b.month BETWEEN $2::date AND $3::date AND (nullif($4, '') IS NULL OR b.cost_center_id = nullif($4, '')::uuid)
		GROUP BY a.id`, c.CompanyID, from, to, f.costCenter, debitCategories)
	if err != nil {
		return nil, nil, err
	}
	planned, err := collectMovements(rows)
	if err != nil {
		return nil, nil, err
	}

	type row struct {
		ID         string          `json:"account_id,omitempty"`
		Code       string          `json:"code,omitempty"`
		Name       string          `json:"name"`
		Heading    bool            `json:"heading"`
		Level      int             `json:"level"`
		Budget     decimal.Decimal `json:"budget"`
		Actual     decimal.Decimal `json:"actual"`
		Difference decimal.Decimal `json:"difference"` // actual minus budget
	}
	type part struct {
		Category string `json:"category"`
		Data     []row  `json:"data"`
		Total    row    `json:"total"`
	}
	list, err := sections(c, pair(actual, planned), true, profitCategories)
	if err != nil {
		return nil, nil, err
	}
	out := []part{}
	sheet := []xlsx.Row{{Bold: true, Cells: []any{"Kode", "Akun", "Anggaran", "Realisasi", "Selisih"}}}
	line := func(bold bool, r row) xlsx.Row {
		return xlsx.Row{Bold: bold, Cells: []any{r.Code, indent(r.Level) + r.Name, r.Budget, r.Actual, r.Difference}}
	}
	for _, s := range list {
		p := part{Category: s.Category, Data: []row{}, Total: row{Name: "Jumlah " + labels[s.Category],
			Budget: *s.PreviousTotal, Actual: s.Total, Difference: s.Total.Sub(*s.PreviousTotal)}}
		for _, a := range s.Data {
			r := row{a.ID, a.Code, a.Name, a.Heading, a.Level, *a.Previous, a.Amount, a.Amount.Sub(*a.Previous)}
			p.Data, sheet = append(p.Data, r), append(sheet, line(false, r))
		}
		out = append(out, p)
		if len(p.Data) > 0 {
			sheet = append(sheet, line(true, p.Total))
		}
	}
	profits := row{Name: "Laba (Rugi) Bersih", Budget: profitOf(totals(planned)).Net, Actual: profitOf(totals(actual)).Net}
	profits.Difference = profits.Actual.Sub(profits.Budget)
	sheet = append(sheet, line(true, profits))
	return map[string]any{"from": from, "to": to, "sections": out, "net_profit": profits},
		titled("Anggaran dan Realisasi", period(from, to), sheet), nil
}
