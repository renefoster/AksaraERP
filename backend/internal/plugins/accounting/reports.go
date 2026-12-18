package accounting

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"erp/internal/ledger"
	"erp/internal/shared/api"
	"erp/internal/shared/xlsx"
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
	// For the Excel files, which go to Indonesian readers as they are.
	labels = map[string]string{
		"current_asset": "Aset Lancar", "non_current_asset": "Aset Tidak Lancar",
		"current_liability": "Liabilitas Jangka Pendek", "non_current_liability": "Liabilitas Jangka Panjang",
		"equity": "Ekuitas", "other_comprehensive_income": "Penghasilan Komprehensif Lain",
		"revenue": "Pendapatan", "cost_of_sales": "Beban Pokok Penjualan", "operating_expense": "Beban Operasional",
		"other_operating_income": "Pendapatan Operasi Lain", "other_operating_expense": "Beban Operasi Lain",
		"investment_income": "Pendapatan Investasi", "investment_expense": "Beban Investasi", "finance_cost": "Beban Pendanaan",
		"income_tax": "Pajak Penghasilan", "discontinued_operation": "Operasi yang Dihentikan",
		"operating": "Aktivitas Operasi", "investing": "Aktivitas Investasi", "financing": "Aktivitas Pendanaan",
	}
)

// report answers with JSON, or with an Excel file when the client asks for ?format=xlsx.
func report(name string, do func(*api.Ctx) (any, []xlsx.Row, error)) func(*api.Ctx) (any, error) {
	return func(c *api.Ctx) (any, error) {
		format := c.Request.URL.Query().Get("format")
		if format != "" && format != "json" && format != "xlsx" {
			return nil, api.BadRequest("format must be json or xlsx")
		}
		out, rows, err := do(c)
		if err != nil || format != "xlsx" {
			return out, err
		}
		var company string
		if err := c.Tx.QueryRow(c, `SELECT name FROM companies WHERE id = $1`, c.CompanyID).Scan(&company); err != nil {
			return nil, err
		}
		rows = append([]xlsx.Row{{Bold: true, Cells: []any{company}}}, rows...)
		body, err := xlsx.Write([]int{18, 48, 20, 20, 20, 20, 20, 20}, rows)
		return api.File{Name: name + ".xlsx", Type: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", Body: body}, err
	}
}

func titled(title, period string, rows []xlsx.Row) []xlsx.Row {
	return append([]xlsx.Row{{Bold: true, Cells: []any{title}}, {Cells: []any{period}}, {}}, rows...)
}

func period(from, to string) string { return from + " s.d. " + to }

func indent(level int) string { return strings.Repeat("    ", level) }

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

// compareDates reads the optional dates of the comparative column; nil when there are none.
func compareDates(c *api.Ctx, names ...string) ([]string, error) {
	if !slices.ContainsFunc(names, func(name string) bool { return c.Request.URL.Query().Get(name) != "" }) {
		return nil, nil
	}
	return dates(c, names...)
}

func dayBefore(date string) string {
	t, _ := ledger.ParseDate(date)
	return t.AddDate(0, 0, -1).Format(time.DateOnly)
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
func trialBalance(c *api.Ctx) (any, []xlsx.Row, error) {
	d, err := dates(c, "from", "to")
	if err != nil {
		return nil, nil, err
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
		return nil, nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[trialRow])
	if err != nil {
		return nil, nil, err
	}
	var debit, credit decimal.Decimal
	sheet := []xlsx.Row{{Bold: true, Cells: []any{"Kode", "Akun", "Saldo Awal", "Debit", "Kredit", "Saldo Akhir"}}}
	for _, r := range list {
		debit, credit = debit.Add(r.Debit), credit.Add(r.Credit)
		sheet = append(sheet, xlsx.Row{Cells: []any{r.Code, r.Name, r.Opening, r.Debit, r.Credit, r.Closing}})
	}
	sheet = append(sheet, xlsx.Row{Bold: true, Cells: []any{nil, "Jumlah", nil, debit, credit}})
	return map[string]any{"from": d[0], "to": d[1], "data": list, "total_debit": debit, "total_credit": credit},
		titled("Neraca Saldo", period(d[0], d[1]), sheet), nil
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

const maxExport = 50000

// generalLedger lists the lines of one account with a running balance, debit minus credit.
// The Excel file has all lines, not one page.
func generalLedger(c *api.Ctx) (any, []xlsx.Row, error) {
	d, err := dates(c, "from", "to")
	if err != nil {
		return nil, nil, err
	}
	limit, offset, err := c.Page()
	if err != nil {
		return nil, nil, err
	}
	export := c.Request.URL.Query().Get("format") == "xlsx"
	if export {
		limit, offset = maxExport, 0
	}
	id, ok := api.ParseID(c.Request.URL.Query().Get("account_id"))
	if !ok {
		return nil, nil, api.BadRequest("account_id must be the id of an account")
	}
	account, err := accounts.Get(c, id)
	if err != nil {
		return nil, nil, err
	}
	var opening, closing decimal.Decimal
	var total int
	err = c.Tx.QueryRow(c, `
		SELECT coalesce(sum(l.debit - l.credit) FILTER (WHERE j.date < $3::date), 0), coalesce(sum(l.debit - l.credit), 0),
		       count(*) FILTER (WHERE j.date >= $3::date)
		FROM journal_lines l JOIN journals j ON j.id = l.journal_id
		WHERE l.company_id = $1 AND l.account_id = $2 AND j.date <= $4::date`, c.CompanyID, id, d[0], d[1]).Scan(&opening, &closing, &total)
	if err != nil {
		return nil, nil, err
	}
	if export && total > maxExport {
		return nil, nil, api.BadRequest(fmt.Sprintf("more than %d lines; choose a shorter period", maxExport))
	}
	rows, err := c.Tx.Query(c, `
		SELECT j.id::text, j.number, j.date::text, j.description, l.memo, l.debit, l.credit,
		       $5::numeric + sum(l.debit - l.credit) OVER (ORDER BY j.date, j.number, l.id)
		FROM journal_lines l JOIN journals j ON j.id = l.journal_id
		WHERE l.company_id = $1 AND l.account_id = $2 AND j.date BETWEEN $3::date AND $4::date
		ORDER BY j.date, j.number, l.id LIMIT $6 OFFSET $7`, c.CompanyID, id, d[0], d[1], opening, limit, offset)
	if err != nil {
		return nil, nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ledgerRow])
	if err != nil {
		return nil, nil, err
	}
	sheet := []xlsx.Row{{Bold: true, Cells: []any{"Nomor", "Keterangan", "Tanggal", "Memo", "Debit", "Kredit", "Saldo"}},
		{Cells: []any{nil, "Saldo Awal", nil, nil, nil, nil, opening}}}
	for _, r := range list {
		sheet = append(sheet, xlsx.Row{Cells: []any{r.Number, r.Description, r.Date, r.Memo, r.Debit, r.Credit, r.Balance}})
	}
	sheet = append(sheet, xlsx.Row{Bold: true, Cells: []any{nil, "Saldo Akhir", nil, nil, nil, nil, closing}})
	return map[string]any{"account": account, "from": d[0], "to": d[1], "opening": opening, "closing": closing, "data": list, "total": total},
		titled("Buku Besar "+account.Code+" "+account.Name, period(d[0], d[1]), sheet), nil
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
	Previous                 decimal.Decimal // the same in the period to compare with, see pair
}

func collectMovements(rows pgx.Rows) ([]movement, error) {
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (m movement, err error) {
		err = row.Scan(&m.ID, &m.Code, &m.Name, &m.Category, &m.ParentID, &m.CashFlow, &m.Amount)
		return m, err
	})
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
	return collectMovements(rows)
}

// pair puts the amounts of two lists next to each other, per account.
func pair(now, previous []movement) []movement {
	out := slices.Clone(now)
	at := map[string]int{}
	for i, m := range out {
		at[m.ID] = i
	}
	for _, m := range previous {
		i, ok := at[m.ID]
		if !ok {
			i, out = len(out), append(out, m)
			out[i].Amount = decimal.Zero
		}
		out[i].Previous = m.Amount
	}
	return out
}

// onNormalSide makes the amounts positive on the normal side of the category.
func (m movement) onNormalSide() movement {
	if !slices.Contains(debitCategories, m.Category) {
		m.Amount, m.Previous = m.Amount.Neg(), m.Previous.Neg()
	}
	return m
}

func totals(list []movement) map[string]decimal.Decimal {
	t := map[string]decimal.Decimal{}
	for _, m := range list {
		t[m.Category] = t[m.Category].Add(m.onNormalSide().Amount)
	}
	return t
}

type amountRow struct {
	ID       string           `json:"account_id"`
	Code     string           `json:"code"`
	Name     string           `json:"name"`
	Heading  bool             `json:"heading"` // the sum of the rows below it with a higher level
	Level    int              `json:"level"`
	Amount   decimal.Decimal  `json:"amount"`
	Previous *decimal.Decimal `json:"previous,omitempty"`
}

type section struct {
	Category      string           `json:"category"`
	Data          []amountRow      `json:"data"`
	Total         decimal.Decimal  `json:"total"` // of the accounts, without the headings
	PreviousTotal *decimal.Decimal `json:"previous_total,omitempty"`
}

// sections groups movements by category and adds the headings above them.
func sections(c *api.Ctx, list []movement, compare bool, names []string) ([]section, error) {
	rows, err := c.Tx.Query(c, `SELECT id::text, code, name, category, parent_id::text, NULL::text, 0::numeric
		FROM ledger_accounts WHERE company_id = $1 AND heading`, c.CompanyID)
	if err != nil {
		return nil, err
	}
	headings, err := collectMovements(rows)
	if err != nil {
		return nil, err
	}
	isHeading := map[string]*movement{}
	for i := range headings {
		isHeading[headings[i].ID] = &headings[i]
	}
	total, used := map[string]movement{}, map[string]bool{}
	below := map[string][]movement{} // by parent id, or by category at the top
	place := func(m movement) {
		key := m.Category
		if m.ParentID != nil {
			key = *m.ParentID
		}
		below[key] = append(below[key], m)
	}
	for _, m := range list {
		m = m.onNormalSide()
		t := total[m.Category]
		t.Amount, t.Previous = t.Amount.Add(m.Amount), t.Previous.Add(m.Previous)
		total[m.Category] = t
		place(m)
		for up := m.ParentID; up != nil; up = isHeading[*up].ParentID {
			h := isHeading[*up]
			h.Amount, h.Previous, used[h.ID] = h.Amount.Add(m.Amount), h.Previous.Add(m.Previous), true
		}
	}
	for _, h := range headings {
		if used[h.ID] {
			place(h)
		}
	}
	previous := func(m movement) *decimal.Decimal {
		if !compare {
			return nil
		}
		return &m.Previous
	}
	out := make([]section, len(names))
	for i, name := range names {
		out[i] = section{name, []amountRow{}, total[name].Amount, previous(total[name])}
		var walk func(key string, level int)
		walk = func(key string, level int) {
			slices.SortFunc(below[key], func(a, b movement) int { return strings.Compare(a.Code, b.Code) })
			for _, m := range below[key] {
				out[i].Data = append(out[i].Data, amountRow{m.ID, m.Code, m.Name, isHeading[m.ID] != nil, level, m.Amount, previous(m)})
				walk(m.ID, level+1)
			}
		}
		walk(name, 0)
	}
	return out, nil
}

// amounts is a row of the Excel file, with the comparative column when there is one.
func amounts(bold bool, code, name string, now decimal.Decimal, previous *decimal.Decimal) xlsx.Row {
	r := xlsx.Row{Bold: bold, Cells: []any{code, name, now}}
	if previous != nil {
		r.Cells = append(r.Cells, *previous)
	}
	return r
}

func header(now string, previous []string) xlsx.Row {
	r := xlsx.Row{Bold: true, Cells: []any{"Kode", "Akun", now}}
	if previous != nil {
		r.Cells = append(r.Cells, strings.Join(previous, " s.d. "))
	}
	return r
}

func (s section) rows() []xlsx.Row {
	if len(s.Data) == 0 {
		return nil
	}
	out := []xlsx.Row{{Bold: true, Cells: []any{nil, labels[s.Category]}}}
	for _, r := range s.Data {
		out = append(out, amounts(false, r.Code, indent(r.Level+1)+r.Name, r.Amount, r.Previous))
	}
	return append(out, amounts(true, "", "Jumlah "+labels[s.Category], s.Total, s.PreviousTotal))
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

func profitOf(t map[string]decimal.Decimal) (p profit) {
	p.Gross = t["revenue"].Sub(t["cost_of_sales"])
	p.Operating = p.Gross.Sub(t["operating_expense"]).Add(t["other_operating_income"]).Sub(t["other_operating_expense"])
	p.BeforeFinancing = p.Operating.Add(t["investment_income"]).Sub(t["investment_expense"])
	p.BeforeTax = p.BeforeFinancing.Sub(t["finance_cost"])
	p.Net = p.BeforeTax.Sub(t["income_tax"]).Add(t["discontinued_operation"])
	p.Comprehensive = p.Net.Add(t["other_comprehensive_income"])
	return p
}

type profitPeriod struct {
	From string `json:"from"`
	To   string `json:"to"`
	profit
}

func profitLoss(c *api.Ctx) (any, []xlsx.Row, error) {
	d, err := dates(c, "from", "to")
	if err != nil {
		return nil, nil, err
	}
	before, err := compareDates(c, "compare_from", "compare_to")
	if err != nil {
		return nil, nil, err
	}
	f, err := filterOf(c)
	if err != nil {
		return nil, nil, err
	}
	list, err := movements(c, d[0], d[1], f)
	if err != nil {
		return nil, nil, err
	}
	now := profitPeriod{d[0], d[1], profitOf(totals(list))}
	var previous *profitPeriod
	if before != nil {
		old, err := movements(c, before[0], before[1], f)
		if err != nil {
			return nil, nil, err
		}
		previous = &profitPeriod{before[0], before[1], profitOf(totals(old))}
		list = pair(list, old)
	}
	parts, err := sections(c, list, before != nil, append(slices.Clone(profitCategories), "other_comprehensive_income"))
	if err != nil {
		return nil, nil, err
	}

	sheet := []xlsx.Row{header(period(d[0], d[1]), before)}
	subtotals := map[string]struct {
		name string
		of   func(profit) decimal.Decimal
	}{
		"cost_of_sales":              {"Laba (Rugi) Bruto", func(p profit) decimal.Decimal { return p.Gross }},
		"other_operating_expense":    {"Laba (Rugi) Operasi", func(p profit) decimal.Decimal { return p.Operating }},
		"investment_expense":         {"Laba (Rugi) sebelum Pendanaan dan Pajak Penghasilan", func(p profit) decimal.Decimal { return p.BeforeFinancing }},
		"finance_cost":               {"Laba (Rugi) sebelum Pajak Penghasilan", func(p profit) decimal.Decimal { return p.BeforeTax }},
		"discontinued_operation":     {"Laba (Rugi) Bersih", func(p profit) decimal.Decimal { return p.Net }},
		"other_comprehensive_income": {"Penghasilan Komprehensif", func(p profit) decimal.Decimal { return p.Comprehensive }},
	}
	for _, s := range parts {
		sheet = append(sheet, s.rows()...)
		if sub, ok := subtotals[s.Category]; ok {
			var old *decimal.Decimal
			if previous != nil {
				v := sub.of(previous.profit)
				old = &v
			}
			sheet = append(sheet, amounts(true, "", sub.name, sub.of(now.profit), old))
		}
	}
	return struct {
		profitPeriod
		Sections []section     `json:"sections"`
		Previous *profitPeriod `json:"previous,omitempty"`
	}{now, parts, previous}, titled("Laporan Laba Rugi", period(d[0], d[1]), sheet), nil
}

type flowRow struct {
	ID       string           `json:"account_id"`
	Code     string           `json:"code"`
	Name     string           `json:"name"`
	Amount   decimal.Decimal  `json:"amount"`
	Previous *decimal.Decimal `json:"previous,omitempty"`
}

type flow struct {
	Data          []flowRow        `json:"data"`
	Total         decimal.Decimal  `json:"total"`
	PreviousTotal *decimal.Decimal `json:"previous_total,omitempty"`
}

type cashPeriod struct {
	From    string          `json:"from"`
	To      string          `json:"to"`
	Net     decimal.Decimal `json:"net_profit"`
	Opening decimal.Decimal `json:"opening_cash"`
	Change  decimal.Decimal `json:"change"`
	Closing decimal.Decimal `json:"closing_cash"`
}

var activities = []string{"operating", "investing", "financing"}

// cashFlowBetween uses the indirect method. Cash changes by exactly the opposite of all other
// accounts together, so every account goes to one activity: its own setting, or else that
// of the nearest heading above it, or else what is usual for its category.
func cashFlowBetween(c *api.Ctx, from, to string) (p cashPeriod, flows map[string]*flow, err error) {
	before, err := movements(c, beginning, dayBefore(from), filter{})
	if err != nil {
		return p, nil, err
	}
	list, err := movements(c, from, to, filter{})
	if err != nil {
		return p, nil, err
	}
	p.From, p.To = from, to
	for _, m := range before {
		if activity(m) == "cash" {
			p.Opening = p.Opening.Add(m.Amount)
		}
	}
	flows = map[string]*flow{}
	for _, name := range activities {
		flows[name] = &flow{Data: []flowRow{}}
	}
	add := func(activity string, m movement, amount decimal.Decimal) {
		if !amount.IsZero() {
			f := flows[activity]
			f.Data, f.Total = append(f.Data, flowRow{ID: m.ID, Code: m.Code, Name: m.Name, Amount: amount}), f.Total.Add(amount)
		}
	}
	for _, m := range list {
		in, where := m.Amount.Neg(), activity(m)
		switch {
		case where == "cash":
			p.Change = p.Change.Add(m.Amount)
		case !slices.Contains(profitCategories, m.Category):
			add(where, m, in)
		default:
			p.Net = p.Net.Add(in)
			if where != "operating" { // take it out of the profit and show it where it belongs
				add("operating", m, in.Neg())
				add(where, m, in)
			}
		}
	}
	flows["operating"].Total = flows["operating"].Total.Add(p.Net)
	if sum := flows["operating"].Total.Add(flows["investing"].Total).Add(flows["financing"].Total); !sum.Equal(p.Change) {
		return p, nil, fmt.Errorf("cash flow of company %s from %s to %s does not balance", c.CompanyID, from, to)
	}
	p.Closing = p.Opening.Add(p.Change)
	return p, flows, nil
}

func cashFlow(c *api.Ctx) (any, []xlsx.Row, error) {
	d, err := dates(c, "from", "to")
	if err != nil {
		return nil, nil, err
	}
	before, err := compareDates(c, "compare_from", "compare_to")
	if err != nil {
		return nil, nil, err
	}
	now, flows, err := cashFlowBetween(c, d[0], d[1])
	if err != nil {
		return nil, nil, err
	}
	var previous *cashPeriod
	if before != nil {
		p, old, err := cashFlowBetween(c, before[0], before[1])
		if err != nil {
			return nil, nil, err
		}
		previous = &p
		for name, f := range flows {
			f.compare(old[name])
		}
	}
	old := func(of func(cashPeriod) decimal.Decimal) *decimal.Decimal {
		if previous == nil {
			return nil
		}
		v := of(*previous)
		return &v
	}
	sheet := []xlsx.Row{header(period(d[0], d[1]), before)}
	for _, name := range activities {
		sheet = append(sheet, xlsx.Row{Bold: true, Cells: []any{nil, labels[name]}})
		if name == "operating" {
			sheet = append(sheet, amounts(false, "", indent(1)+"Laba (Rugi) Bersih", now.Net, old(func(p cashPeriod) decimal.Decimal { return p.Net })))
		}
		for _, r := range flows[name].Data {
			sheet = append(sheet, amounts(false, r.Code, indent(1)+r.Name, r.Amount, r.Previous))
		}
		sheet = append(sheet, amounts(true, "", "Arus Kas dari "+labels[name], flows[name].Total, flows[name].PreviousTotal))
	}
	sheet = append(sheet,
		amounts(true, "", "Kenaikan (Penurunan) Kas", now.Change, old(func(p cashPeriod) decimal.Decimal { return p.Change })),
		amounts(false, "", "Kas Awal Periode", now.Opening, old(func(p cashPeriod) decimal.Decimal { return p.Opening })),
		amounts(true, "", "Kas Akhir Periode", now.Closing, old(func(p cashPeriod) decimal.Decimal { return p.Closing })))
	return struct {
		cashPeriod
		Operating *flow       `json:"operating"`
		Investing *flow       `json:"investing"`
		Financing *flow       `json:"financing"`
		Previous  *cashPeriod `json:"previous,omitempty"`
	}{now, flows["operating"], flows["investing"], flows["financing"], previous}, titled("Laporan Arus Kas", period(d[0], d[1]), sheet), nil
}

// compare adds the amounts of another period to the rows.
func (f *flow) compare(old *flow) {
	f.PreviousTotal = &old.Total
	rows := map[string]flowRow{}
	for _, r := range f.Data {
		r.Previous = &decimal.Decimal{}
		rows[r.ID] = r
	}
	for _, o := range old.Data {
		r, ok := rows[o.ID]
		if !ok {
			r = flowRow{ID: o.ID, Code: o.Code, Name: o.Name}
		}
		r.Previous = &o.Amount
		rows[o.ID] = r
	}
	f.Data = slices.SortedFunc(maps.Values(rows), func(a, b flowRow) int { return strings.Compare(a.Code, b.Code) })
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
func equityChanges(c *api.Ctx) (any, []xlsx.Row, error) {
	d, err := dates(c, "from", "to")
	if err != nil {
		return nil, nil, err
	}
	before, err := movements(c, beginning, dayBefore(d[0]), filter{})
	if err != nil {
		return nil, nil, err
	}
	during, err := movements(c, d[0], d[1], filter{})
	if err != nil {
		return nil, nil, err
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
	collect(during, func(r *equityRow) *decimal.Decimal { return &r.Change })
	list := []equityRow{}
	for _, r := range accounts {
		list = append(list, *r)
	}
	slices.SortFunc(list, func(a, b equityRow) int { return strings.Compare(a.Code, b.Code) })
	sheet := []xlsx.Row{{Bold: true, Cells: []any{"Kode", "Akun", "Saldo Awal", "Perubahan", "Saldo Akhir"}}}
	for _, r := range list {
		sheet = append(sheet, xlsx.Row{Cells: []any{r.Code, r.Name, r.Opening, r.Change, r.Closing}})
	}
	sheet = append(sheet, xlsx.Row{Cells: []any{nil, "Akumulasi Laba (Rugi)", profits.Opening, profits.Change, profits.Closing}},
		xlsx.Row{Bold: true, Cells: []any{nil, "Jumlah Ekuitas", total.Opening, total.Change, total.Closing}})
	return map[string]any{"from": d[0], "to": d[1], "data": list, "profit": profits, "total": total},
		titled("Laporan Perubahan Ekuitas", period(d[0], d[1]), sheet), nil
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

type position struct {
	Date        string          `json:"date"`
	YearStart   string          `json:"fiscal_year_start"`
	Earlier     decimal.Decimal `json:"earlier_profit"`
	Current     decimal.Decimal `json:"current_profit"`
	Assets      decimal.Decimal `json:"total_assets"`
	Liabilities decimal.Decimal `json:"total_liabilities"`
	Equity      decimal.Decimal `json:"total_equity"`
}

// positionAt needs no year-end journal: profit of earlier fiscal years counts as
// retained earnings, and this year's profit is shown separately.
func positionAt(c *api.Ctx, day string, startMonth int) (p position, all []movement, err error) {
	date, _ := ledger.ParseDate(day)
	p.Date, p.YearStart = day, fiscalYearStart(date, startMonth).Format(time.DateOnly)
	if all, err = movements(c, beginning, day, filter{}); err != nil {
		return p, nil, err
	}
	current, err := movements(c, p.YearStart, day, filter{})
	if err != nil {
		return p, nil, err
	}
	t := totals(all)
	p.Current = profitOf(totals(current)).Net
	p.Earlier = profitOf(t).Net.Sub(p.Current)
	p.Assets = t["current_asset"].Add(t["non_current_asset"])
	p.Liabilities = t["current_liability"].Add(t["non_current_liability"])
	p.Equity = t["equity"].Add(t["other_comprehensive_income"]).Add(p.Earlier).Add(p.Current)
	if !p.Assets.Equal(p.Liabilities.Add(p.Equity)) {
		return p, nil, fmt.Errorf("balance sheet of company %s at %s does not balance", c.CompanyID, day)
	}
	return p, all, nil
}

func balanceSheet(c *api.Ctx) (any, []xlsx.Row, error) {
	d, err := dates(c, "date")
	if err != nil {
		return nil, nil, err
	}
	before, err := compareDates(c, "compare_date")
	if err != nil {
		return nil, nil, err
	}
	s, err := getSettings(c, "")
	if err != nil {
		return nil, nil, err
	}
	now, list, err := positionAt(c, d[0], s.FiscalStartMonth)
	if err != nil {
		return nil, nil, err
	}
	var previous *position
	if before != nil {
		p, old, err := positionAt(c, before[0], s.FiscalStartMonth)
		if err != nil {
			return nil, nil, err
		}
		previous, list = &p, pair(list, old)
	}
	parts, err := sections(c, list, before != nil, sheetCategories)
	if err != nil {
		return nil, nil, err
	}
	sheet := []xlsx.Row{header(d[0], before)}
	line := func(bold bool, name string, of func(position) decimal.Decimal) {
		var old *decimal.Decimal
		if previous != nil {
			v := of(*previous)
			old = &v
		}
		sheet = append(sheet, amounts(bold, "", name, of(now), old))
	}
	for _, s := range parts {
		sheet = append(sheet, s.rows()...)
		switch s.Category {
		case "non_current_asset":
			line(true, "JUMLAH ASET", func(p position) decimal.Decimal { return p.Assets })
		case "non_current_liability":
			line(true, "JUMLAH LIABILITAS", func(p position) decimal.Decimal { return p.Liabilities })
		}
	}
	line(false, "Laba (Rugi) Tahun Sebelumnya", func(p position) decimal.Decimal { return p.Earlier })
	line(false, "Laba (Rugi) Tahun Berjalan", func(p position) decimal.Decimal { return p.Current })
	line(true, "JUMLAH EKUITAS", func(p position) decimal.Decimal { return p.Equity })
	line(true, "JUMLAH LIABILITAS DAN EKUITAS", func(p position) decimal.Decimal { return p.Liabilities.Add(p.Equity) })
	return struct {
		position
		Sections []section `json:"sections"`
		Previous *position `json:"previous,omitempty"`
	}{now, parts, previous}, titled("Laporan Posisi Keuangan", "Per "+d[0], sheet), nil
}
