package accounting

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"erp/internal/ledger"
	"erp/internal/shared/api"
)

// The categories in report order, chosen so that the same books give the statements of
// SAK EMKM, SAK EP and PSAK 118.
var (
	sheetCategories  = []string{"current_asset", "non_current_asset", "current_liability", "non_current_liability", "equity", "other_comprehensive_income"}
	profitCategories = []string{"revenue", "cost_of_sales", "operating_expense", "other_operating_income", "other_operating_expense",
		"investment_income", "investment_expense", "finance_cost", "income_tax", "discontinued_operation"}
	categories = slices.Concat(sheetCategories, profitCategories)
	// These normally have a debit balance, the others a credit balance.
	debitCategories = []string{"current_asset", "non_current_asset", "cost_of_sales", "operating_expense", "other_operating_expense",
		"investment_expense", "finance_cost", "income_tax"}
)

// dates reads required dates from the query string.
func dates(c *api.Ctx, names ...string) ([]string, error) {
	out := make([]string, len(names))
	for i, name := range names {
		out[i] = c.Request.URL.Query().Get(name)
		if _, ok := ledger.ParseDate(out[i]); !ok {
			return nil, api.BadRequest(name + " must be a date such as 2026-01-31")
		}
	}
	if len(out) == 2 && out[0] > out[1] {
		return nil, api.BadRequest(names[0] + " must not be after " + names[1])
	}
	return out, nil
}

type trialRow struct {
	ID       string          `json:"account_id"`
	Code     string          `json:"code"`
	Name     string          `json:"name"`
	Category string          `json:"category"`
	Opening  decimal.Decimal `json:"opening"`
	Debit    decimal.Decimal `json:"debit"`
	Credit   decimal.Decimal `json:"credit"`
	Closing  decimal.Decimal `json:"closing"`
}

// trialBalance shows opening and closing as debit minus credit, so they add up to zero.
func trialBalance(c *api.Ctx) (any, error) {
	d, err := dates(c, "from", "to")
	if err != nil {
		return nil, err
	}
	rows, err := c.Tx.Query(c, `
		SELECT a.id::text, a.code, a.name, a.category,
		       coalesce(sum(l.debit - l.credit) FILTER (WHERE j.date < $2::date), 0),
		       coalesce(sum(l.debit) FILTER (WHERE j.date >= $2::date), 0),
		       coalesce(sum(l.credit) FILTER (WHERE j.date >= $2::date), 0),
		       sum(l.debit - l.credit)
		FROM journal_lines l JOIN journals j ON j.id = l.journal_id JOIN ledger_accounts a ON a.id = l.account_id
		WHERE l.company_id = $1 AND j.date <= $3::date GROUP BY a.id ORDER BY a.code`, c.CompanyID, d[0], d[1])
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[trialRow])
	if err != nil {
		return nil, err
	}
	var debit, credit decimal.Decimal
	for _, r := range list {
		debit, credit = debit.Add(r.Debit), credit.Add(r.Credit)
	}
	return map[string]any{"from": d[0], "to": d[1], "data": list, "total_debit": debit, "total_credit": credit}, nil
}

type ledgerRow struct {
	JournalID   string          `json:"journal_id"`
	Number      string          `json:"number"`
	Date        string          `json:"date"`
	Description string          `json:"description"`
	Memo        string          `json:"memo"`
	Debit       decimal.Decimal `json:"debit"`
	Credit      decimal.Decimal `json:"credit"`
	Balance     decimal.Decimal `json:"balance"`
}

// generalLedger lists the lines of one account with a running balance, debit minus credit.
func generalLedger(c *api.Ctx) (any, error) {
	d, err := dates(c, "from", "to")
	if err != nil {
		return nil, err
	}
	limit, offset, err := c.Page()
	if err != nil {
		return nil, err
	}
	id, ok := api.ParseID(c.Request.URL.Query().Get("account_id"))
	if !ok {
		return nil, api.BadRequest("account_id must be the id of an account")
	}
	account, err := accounts.Get(c, id)
	if err != nil {
		return nil, err
	}
	var opening, closing decimal.Decimal
	var total int
	err = c.Tx.QueryRow(c, `
		SELECT coalesce(sum(l.debit - l.credit) FILTER (WHERE j.date < $3::date), 0), coalesce(sum(l.debit - l.credit), 0),
		       count(*) FILTER (WHERE j.date >= $3::date)
		FROM journal_lines l JOIN journals j ON j.id = l.journal_id
		WHERE l.company_id = $1 AND l.account_id = $2 AND j.date <= $4::date`, c.CompanyID, id, d[0], d[1]).Scan(&opening, &closing, &total)
	if err != nil {
		return nil, err
	}
	rows, err := c.Tx.Query(c, `
		SELECT j.id::text, j.number, j.date::text, j.description, l.memo, l.debit, l.credit,
		       $5::numeric + sum(l.debit - l.credit) OVER (ORDER BY j.date, j.number, l.id)
		FROM journal_lines l JOIN journals j ON j.id = l.journal_id
		WHERE l.company_id = $1 AND l.account_id = $2 AND j.date BETWEEN $3::date AND $4::date
		ORDER BY j.date, j.number, l.id LIMIT $6 OFFSET $7`, c.CompanyID, id, d[0], d[1], opening, limit, offset)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ledgerRow])
	return map[string]any{"account": account, "from": d[0], "to": d[1], "opening": opening, "closing": closing, "data": list, "total": total}, err
}

// filter limits a report to a branch or a cost center, from the query string.
type filter struct{ branch, costCenter string }

func filterOf(c *api.Ctx) (filter, error) {
	f := filter{c.Request.URL.Query().Get("branch_id"), c.Request.URL.Query().Get("cost_center_id")}
	for _, id := range []string{f.branch, f.costCenter} {
		if _, ok := api.ParseID(id); id != "" && !ok {
			return f, api.BadRequest("branch_id and cost_center_id must be ids")
		}
	}
	return f, nil
}

// movement is the sum of an account's lines between two dates, as debit minus credit.
type movement struct {
	ID, Code, Name, Category string
	ParentID, CashFlow       *string
	Amount                   decimal.Decimal
}

func movements(c *api.Ctx, from, to string, f filter) ([]movement, error) {
	rows, err := c.Tx.Query(c, `
		SELECT a.id::text, a.code, a.name, a.category, a.parent_id::text,
		       (WITH RECURSIVE up AS (
		            SELECT a.parent_id, a.cash_flow
		            UNION ALL SELECT p.parent_id, p.cash_flow FROM up JOIN ledger_accounts p ON p.id = up.parent_id WHERE up.cash_flow IS NULL)
		        SELECT cash_flow FROM up WHERE cash_flow IS NOT NULL),
		       sum(l.debit - l.credit)
		FROM journal_lines l JOIN journals j ON j.id = l.journal_id JOIN ledger_accounts a ON a.id = l.account_id
		WHERE l.company_id = $1 AND j.date BETWEEN $2::date AND $3::date
		  AND (nullif($4, '') IS NULL OR l.branch_id = nullif($4, '')::uuid)
		  AND (nullif($5, '') IS NULL OR l.cost_center_id = nullif($5, '')::uuid)
		GROUP BY a.id ORDER BY a.code`, c.CompanyID, from, to, f.branch, f.costCenter)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[movement])
}

type amountRow struct {
	ID      string          `json:"account_id"`
	Code    string          `json:"code"`
	Name    string          `json:"name"`
	Heading bool            `json:"heading"` // the sum of the rows below it with a higher level
	Level   int             `json:"level"`
	Amount  decimal.Decimal `json:"amount"`
}

type section struct {
	Category string          `json:"category"`
	Data     []amountRow     `json:"data"`
	Total    decimal.Decimal `json:"total"` // of the accounts, without the headings
}

// sections groups movements by category and adds the headings above them. Amounts are
// positive on the normal side of the category.
func sections(c *api.Ctx, list []movement, names []string) ([]section, map[string]decimal.Decimal, error) {
	rows, err := c.Tx.Query(c, `SELECT id::text, code, name, category, parent_id::text, NULL::text, 0::numeric
		FROM ledger_accounts WHERE company_id = $1 AND heading`, c.CompanyID)
	if err != nil {
		return nil, nil, err
	}
	headings, err := pgx.CollectRows(rows, pgx.RowToStructByPos[movement])
	if err != nil {
		return nil, nil, err
	}
	isHeading := map[string]*movement{}
	for i := range headings {
		isHeading[headings[i].ID] = &headings[i]
	}
	totals, used := map[string]decimal.Decimal{}, map[string]bool{}
	below := map[string][]movement{} // by parent id, or by category at the top
	place := func(m movement) {
		key := m.Category
		if m.ParentID != nil {
			key = *m.ParentID
		}
		below[key] = append(below[key], m)
	}
	for _, m := range list {
		if !slices.Contains(debitCategories, m.Category) {
			m.Amount = m.Amount.Neg()
		}
		totals[m.Category] = totals[m.Category].Add(m.Amount)
		place(m)
		for up := m.ParentID; up != nil; up = isHeading[*up].ParentID {
			h := isHeading[*up]
			h.Amount, used[h.ID] = h.Amount.Add(m.Amount), true
		}
	}
	for _, h := range headings {
		if used[h.ID] {
			place(h)
		}
	}
	out := make([]section, len(names))
	for i, name := range names {
		out[i] = section{Category: name, Data: []amountRow{}, Total: totals[name]}
		var walk func(key string, level int)
		walk = func(key string, level int) {
			slices.SortFunc(below[key], func(a, b movement) int { return strings.Compare(a.Code, b.Code) })
			for _, m := range below[key] {
				out[i].Data = append(out[i].Data, amountRow{m.ID, m.Code, m.Name, isHeading[m.ID] != nil, level, m.Amount})
				walk(m.ID, level+1)
			}
		}
		walk(name, 0)
	}
	return out, totals, nil
}

// profit holds the subtotals. Operating profit and profit before financing and tax are
// the ones PSAK 118 requires; gross profit and profit before tax are usual in Indonesia.
type profit struct {
	Gross           decimal.Decimal `json:"gross_profit"`
	Operating       decimal.Decimal `json:"operating_profit"`
	BeforeFinancing decimal.Decimal `json:"profit_before_financing_and_tax"`
	BeforeTax       decimal.Decimal `json:"profit_before_tax"`
	Net             decimal.Decimal `json:"net_profit"`
	Comprehensive   decimal.Decimal `json:"comprehensive_income"`
}

func profitBetween(c *api.Ctx, from, to string, f filter) (list []section, p profit, err error) {
	all, err := movements(c, from, to, f)
	if err != nil {
		return nil, p, err
	}
	list, t, err := sections(c, all, append(slices.Clone(profitCategories), "other_comprehensive_income"))
	p.Gross = t["revenue"].Sub(t["cost_of_sales"])
	p.Operating = p.Gross.Sub(t["operating_expense"]).Add(t["other_operating_income"]).Sub(t["other_operating_expense"])
	p.BeforeFinancing = p.Operating.Add(t["investment_income"]).Sub(t["investment_expense"])
	p.BeforeTax = p.BeforeFinancing.Sub(t["finance_cost"])
	p.Net = p.BeforeTax.Sub(t["income_tax"]).Add(t["discontinued_operation"])
	p.Comprehensive = p.Net.Add(t["other_comprehensive_income"])
	return list, p, err
}

func profitLoss(c *api.Ctx) (any, error) {
	d, err := dates(c, "from", "to")
	if err != nil {
		return nil, err
	}
	f, err := filterOf(c)
	if err != nil {
		return nil, err
	}
	list, p, err := profitBetween(c, d[0], d[1], f)
	return struct {
		From     string    `json:"from"`
		To       string    `json:"to"`
		Sections []section `json:"sections"`
		profit
	}{d[0], d[1], list, p}, err
}

type flowRow struct {
	ID     string          `json:"account_id"`
	Code   string          `json:"code"`
	Name   string          `json:"name"`
	Amount decimal.Decimal `json:"amount"`
}

type flow struct {
	Data  []flowRow       `json:"data"`
	Total decimal.Decimal `json:"total"`
}

// cashFlow uses the indirect method. Cash changes by exactly the opposite of all other
// accounts together, so every account goes to one activity: its own setting, or else that
// of the nearest heading above it, or else what is usual for its category.
func cashFlow(c *api.Ctx) (any, error) {
	d, err := dates(c, "from", "to")
	if err != nil {
		return nil, err
	}
	from, _ := ledger.ParseDate(d[0])
	before, err := movements(c, beginning, from.AddDate(0, 0, -1).Format(time.DateOnly), filter{})
	if err != nil {
		return nil, err
	}
	period, err := movements(c, d[0], d[1], filter{})
	if err != nil {
		return nil, err
	}
	var opening, change, net decimal.Decimal
	for _, m := range before {
		if activity(m) == "cash" {
			opening = opening.Add(m.Amount)
		}
	}
	flows := map[string]*flow{"operating": {Data: []flowRow{}}, "investing": {Data: []flowRow{}}, "financing": {Data: []flowRow{}}}
	add := func(activity string, m movement, amount decimal.Decimal) {
		if !amount.IsZero() {
			f := flows[activity]
			f.Data, f.Total = append(f.Data, flowRow{m.ID, m.Code, m.Name, amount}), f.Total.Add(amount)
		}
	}
	for _, m := range period {
		in, where := m.Amount.Neg(), activity(m)
		switch {
		case where == "cash":
			change = change.Add(m.Amount)
		case !slices.Contains(profitCategories, m.Category):
			add(where, m, in)
		default:
			net = net.Add(in)
			if where != "operating" { // take it out of the profit and show it where it belongs
				add("operating", m, in.Neg())
				add(where, m, in)
			}
		}
	}
	flows["operating"].Total = flows["operating"].Total.Add(net)
	if total := flows["operating"].Total.Add(flows["investing"].Total).Add(flows["financing"].Total); !total.Equal(change) {
		return nil, fmt.Errorf("cash flow of company %s from %s to %s does not balance", c.CompanyID, d[0], d[1])
	}
	return map[string]any{"from": d[0], "to": d[1], "net_profit": net,
		"operating": flows["operating"], "investing": flows["investing"], "financing": flows["financing"],
		"opening_cash": opening, "change": change, "closing_cash": opening.Add(change)}, nil
}

func activity(m movement) string {
	switch {
	case m.CashFlow != nil:
		// A cash account is never part of the profit, whatever its setting says.
		if *m.CashFlow != "cash" || !slices.Contains(profitCategories, m.Category) {
			return *m.CashFlow
		}
	case m.Category == "non_current_asset":
		return "investing"
	case m.Category == "non_current_liability", m.Category == "equity", m.Category == "other_comprehensive_income":
		return "financing"
	}
	return "operating"
}

type equityRow struct {
	ID      string          `json:"account_id,omitempty"`
	Code    string          `json:"code,omitempty"`
	Name    string          `json:"name,omitempty"`
	Opening decimal.Decimal `json:"opening"`
	Change  decimal.Decimal `json:"change"`
	Closing decimal.Decimal `json:"closing"`
}

// equityChanges shows each equity account and the profit that is not moved to one.
func equityChanges(c *api.Ctx) (any, error) {
	d, err := dates(c, "from", "to")
	if err != nil {
		return nil, err
	}
	from, _ := ledger.ParseDate(d[0])
	before, err := movements(c, beginning, from.AddDate(0, 0, -1).Format(time.DateOnly), filter{})
	if err != nil {
		return nil, err
	}
	period, err := movements(c, d[0], d[1], filter{})
	if err != nil {
		return nil, err
	}
	var profits, total equityRow
	accounts := map[string]*equityRow{}
	collect := func(list []movement, column func(*equityRow) *decimal.Decimal) {
		for _, m := range list {
			row := &profits
			if m.Category == "equity" || m.Category == "other_comprehensive_income" {
				if accounts[m.ID] == nil {
					accounts[m.ID] = &equityRow{ID: m.ID, Code: m.Code, Name: m.Name}
				}
				row = accounts[m.ID]
			} else if !slices.Contains(profitCategories, m.Category) {
				continue
			}
			for _, r := range []*equityRow{row, &total} {
				*column(r) = column(r).Sub(m.Amount)
				r.Closing = r.Closing.Sub(m.Amount)
			}
		}
	}
	collect(before, func(r *equityRow) *decimal.Decimal { return &r.Opening })
	collect(period, func(r *equityRow) *decimal.Decimal { return &r.Change })
	list := []equityRow{}
	for _, r := range accounts {
		list = append(list, *r)
	}
	slices.SortFunc(list, func(a, b equityRow) int { return strings.Compare(a.Code, b.Code) })
	return map[string]any{"from": d[0], "to": d[1], "data": list, "profit": profits, "total": total}, nil
}

const beginning = "0001-01-01"

// fiscalYearStart returns the first day of the fiscal year that contains date.
func fiscalYearStart(date time.Time, startMonth int) time.Time {
	year := date.Year()
	if int(date.Month()) < startMonth {
		year--
	}
	return time.Date(year, time.Month(startMonth), 1, 0, 0, 0, 0, time.UTC)
}

// balanceSheet needs no year-end journal: profit of earlier fiscal years counts as
// retained earnings, and this year's profit is shown separately.
func balanceSheet(c *api.Ctx) (any, error) {
	d, err := dates(c, "date")
	if err != nil {
		return nil, err
	}
	s, err := getSettings(c, "")
	if err != nil {
		return nil, err
	}
	date, _ := ledger.ParseDate(d[0])
	start := fiscalYearStart(date, s.FiscalStartMonth)
	all, err := movements(c, beginning, d[0], filter{})
	if err != nil {
		return nil, err
	}
	list, t, err := sections(c, all, sheetCategories)
	if err != nil {
		return nil, err
	}
	_, earlier, err := profitBetween(c, beginning, start.AddDate(0, 0, -1).Format(time.DateOnly), filter{})
	if err != nil {
		return nil, err
	}
	_, current, err := profitBetween(c, start.Format(time.DateOnly), d[0], filter{})
	if err != nil {
		return nil, err
	}
	assets := t["current_asset"].Add(t["non_current_asset"])
	liabilities := t["current_liability"].Add(t["non_current_liability"])
	equity := t["equity"].Add(t["other_comprehensive_income"]).Add(earlier.Net).Add(current.Net)
	if !assets.Equal(liabilities.Add(equity)) {
		return nil, fmt.Errorf("balance sheet of company %s at %s does not balance", c.CompanyID, d[0])
	}
	return map[string]any{"date": d[0], "fiscal_year_start": start.Format(time.DateOnly), "sections": list,
		"earlier_profit": earlier.Net, "current_profit": current.Net,
		"total_assets": assets, "total_liabilities": liabilities, "total_equity": equity}, nil
}
