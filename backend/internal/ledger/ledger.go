// Package ledger is the journal engine every module posts through. It has no routes and
// does not check permissions; the calling module does. Rules: docs/ACCOUNTING.md.
package ledger

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"erp/internal/shared/api"
	"erp/internal/shared/crud"
)

// Entry is a journal to post. Source names the posting module and SourceID its document;
// the same document cannot be posted twice.
type Entry struct {
	Date        string // YYYY-MM-DD
	Description string
	Source      string
	SourceID    string // optional
	Lines       []Line
}

// Line is a debit or a credit on one account, named by its id or by its role.
type Line struct {
	AccountID string          `json:"account_id"`
	Role      string          `json:"role"`
	Debit     decimal.Decimal `json:"debit"`
	Credit    decimal.Decimal `json:"credit"`
	Details
}

// Details are the optional parts of a line.
type Details struct {
	Memo          string           `json:"memo"`
	BranchID      *string          `json:"branch_id"`
	CostCenterID  *string          `json:"cost_center_id"`
	Currency      *string          `json:"currency"` // with ForeignAmount: the original amount in another currency
	ForeignAmount *decimal.Decimal `json:"foreign_amount"`
}

type Journal struct {
	ID          string          `json:"id" db:"id"`
	Number      string          `json:"number" db:"number"`
	Date        string          `json:"date" db:"date"`
	Description string          `json:"description" db:"description"`
	Source      string          `json:"source" db:"source"`
	SourceID    *string         `json:"source_id" db:"source_id"`
	Reverses    *string         `json:"reverses" db:"reverses"`
	ReversedBy  *string         `json:"reversed_by" db:"reversed_by"`
	Total       decimal.Decimal `json:"total" db:"total"`
	CreatedAt   time.Time       `json:"created_at" db:"created_at"`
	Lines       []PostedLine    `json:"lines,omitempty" db:"-"`
}

type PostedLine struct {
	AccountID   string          `json:"account_id"`
	AccountCode string          `json:"account_code"`
	AccountName string          `json:"account_name"`
	Debit       decimal.Decimal `json:"debit"`
	Credit      decimal.Decimal `json:"credit"`
	Details
}

type readOnly struct{}

func (*readOnly) Validate() error { return nil }

// Journals lists and reads; writing goes through Post and Reverse.
var Journals = &crud.Store[Journal, readOnly, *readOnly]{
	Entity: "journal", Table: "journals", View: "journal_list", CompanyScoped: true, Order: "date DESC, number DESC",
	Search: []string{"number", "description"}, Filters: []string{"source", "source_id"},
}

const MaxLines = 1000

var (
	maxAmount = decimal.New(1, 15)
	currency  = regexp.MustCompile(`^[A-Z]{3}$`)
)

// ValidAmount accepts zero or more with at most two decimals. It looks at the exponent
// first, because calculating with a number like 1e9999 is needlessly slow.
func ValidAmount(d decimal.Decimal) bool {
	return d.Exponent() >= -20 && d.Exponent() <= 15 && !d.IsNegative() && d.LessThan(maxAmount) && d.Equal(d.Round(2))
}

// ParseDate accepts a date as YYYY-MM-DD.
func ParseDate(s string) (time.Time, bool) {
	t, err := time.Parse(time.DateOnly, s)
	return t, err == nil && t.Year() >= 1900
}

// Post writes a journal in the caller's transaction and company.
func Post(c *api.Ctx, e Entry) (*Journal, error) {
	e.Description = strings.TrimSpace(e.Description)
	f := api.Fields{}
	_, ok := ParseDate(e.Date)
	f.Check(ok, "date", "must be a date such as 2026-01-31")
	f.Check(e.Description != "" && len(e.Description) <= 500, "description", "must be 1 to 500 characters")
	f.Check(len(e.Lines) >= 2 && len(e.Lines) <= MaxLines, "lines", fmt.Sprintf("must be 2 to %d lines", MaxLines))
	if err := f.Err(); err != nil {
		return nil, err
	}
	var debit, credit decimal.Decimal
	for i, l := range e.Lines {
		at := fmt.Sprintf("lines[%d]", i)
		ok := ValidAmount(l.Debit) && ValidAmount(l.Credit)
		f.Check(ok, at, "amounts must be positive, with at most two decimals")
		if ok {
			f.Check(l.Debit.IsZero() != l.Credit.IsZero(), at, "must have either a debit or a credit")
			debit, credit = debit.Add(l.Debit), credit.Add(l.Credit)
		}
		f.Check((l.AccountID == "") != (l.Role == ""), at, "must name an account by id or by role")
		f.Check(len(l.Memo) <= 500, at, "memo must be at most 500 characters")
		f.Check((l.Currency == nil) == (l.ForeignAmount == nil), at, "currency and foreign_amount go together")
		if l.Currency != nil && l.ForeignAmount != nil {
			f.Check(currency.MatchString(*l.Currency), at, "currency must be a three-letter code such as USD")
			f.Check(ValidAmount(*l.ForeignAmount) && !l.ForeignAmount.IsZero(), at, "foreign_amount must be positive, with at most two decimals")
		}
	}
	f.Check(debit.Equal(credit), "lines", "debit and credit must be equal")
	if err := f.Err(); err != nil {
		return nil, err
	}
	if err := resolve(c, e.Lines); err != nil {
		return nil, err
	}
	return write(c, e, debit, nil)
}

// resolve fills in the account of lines that name a role, and refuses accounts that are
// unknown, inactive or a heading.
func resolve(c *api.Ctx, lines []Line) error {
	rows, err := c.Tx.Query(c, `SELECT id::text, coalesce(role, ''), active AND NOT heading FROM ledger_accounts WHERE company_id = $1`, c.CompanyID)
	if err != nil {
		return err
	}
	type account struct {
		ID, Role string
		Open     bool
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[account])
	if err != nil {
		return err
	}
	byID, byRole := map[string]account{}, map[string]account{}
	for _, a := range list {
		byID[a.ID] = a
		if a.Role != "" {
			byRole[a.Role] = a
		}
	}
	f := api.Fields{}
	for i := range lines {
		l := &lines[i]
		var a account
		if l.Role != "" {
			a = byRole[l.Role]
			l.AccountID = a.ID
		} else if id, ok := api.ParseID(l.AccountID); ok {
			a = byID[id]
		}
		f.Check(a.Open, fmt.Sprintf("lines[%d]", i), "the account does not exist, is inactive or is a heading")
	}
	return f.Err()
}

// Reverse posts the opposite of a journal. source is the calling module: it can only
// reverse its own journals, so a document and its journal never disagree.
func Reverse(c *api.Ctx, id, source, date, description string) (*Journal, error) {
	old, err := Get(c, id)
	if err != nil {
		return nil, err
	}
	switch {
	case old.Source != source:
		return nil, api.Conflict("other_source", "this journal belongs to "+old.Source+"; cancel it there")
	case old.Reverses != nil:
		return nil, api.Conflict("is_reversal", "a reversing journal cannot be reversed; post a new journal")
	case old.ReversedBy != nil:
		return nil, api.Conflict("already_reversed", "this journal is already reversed")
	}
	description = strings.TrimSpace(description)
	if description == "" {
		description = "Reversal of " + old.Number
	}
	f := api.Fields{}
	_, ok := ParseDate(date)
	f.Check(ok && date >= old.Date, "date", "must be a date on or after "+old.Date)
	f.Check(len(description) <= 500, "description", "must be at most 500 characters")
	if err := f.Err(); err != nil {
		return nil, err
	}
	e := Entry{Date: date, Description: description, Source: old.Source}
	if old.SourceID != nil {
		e.SourceID = *old.SourceID
	}
	for _, l := range old.Lines { // inactive accounts are fine here
		e.Lines = append(e.Lines, Line{AccountID: l.AccountID, Debit: l.Credit, Credit: l.Debit, Details: l.Details})
	}
	return write(c, e, old.Total, &old.ID)
}

func write(c *api.Ctx, e Entry, total decimal.Decimal, reverses *string) (*Journal, error) {
	var closed *string
	var isClosed bool
	// The same lock as the trigger check_period, taken here to give a clear answer.
	err := c.Tx.QueryRow(c, `SELECT closed_until::text, coalesce($2::date <= closed_until, false) FROM ledger_settings WHERE company_id = $1 FOR SHARE`,
		c.CompanyID, e.Date).Scan(&closed, &isClosed)
	if err != nil {
		return nil, err
	}
	if isClosed {
		return nil, api.Conflict("period_closed", "the books are closed until "+*closed)
	}
	number, err := NextNumber(c, "JRN-"+e.Date[:4])
	if err != nil {
		return nil, err
	}
	var id string
	err = c.Tx.QueryRow(c, `
		INSERT INTO journals (tenant_id, company_id, number, date, description, source, source_id, reverses, total)
		VALUES ($1, $2, $3, $4::date, $5, $6, nullif($7, '')::uuid, $8, $9) RETURNING id::text`,
		c.User.TenantID, c.CompanyID, number, e.Date, e.Description, e.Source, e.SourceID, reverses, total).Scan(&id)
	if err != nil {
		return nil, err
	}
	b := &pgx.Batch{}
	for _, l := range e.Lines {
		b.Queue(`INSERT INTO journal_lines (tenant_id, company_id, journal_id, account_id, debit, credit, memo, branch_id, cost_center_id, currency, foreign_amount)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
			c.User.TenantID, c.CompanyID, id, l.AccountID, l.Debit, l.Credit, l.Memo, l.BranchID, l.CostCenterID, l.Currency, l.ForeignAmount)
	}
	if err := c.Tx.SendBatch(c, b).Close(); err != nil {
		return nil, err
	}
	out, err := Get(c, id)
	if err != nil {
		return nil, err
	}
	action := "post"
	if reverses != nil {
		action = "reverse"
	}
	return out, c.Audit(action, "journal", id, nil, out)
}

// Get returns a journal with its lines.
func Get(c *api.Ctx, id string) (*Journal, error) {
	j, err := Journals.Get(c, id)
	if err != nil {
		return nil, err
	}
	rows, err := c.Tx.Query(c, `
		SELECT l.account_id::text, a.code, a.name, l.debit, l.credit,
		       l.memo, l.branch_id::text, l.cost_center_id::text, l.currency::text, l.foreign_amount
		FROM journal_lines l JOIN ledger_accounts a ON a.id = l.account_id
		WHERE l.company_id = $1 AND l.journal_id = $2 ORDER BY l.id`, c.CompanyID, id)
	if err != nil {
		return nil, err
	}
	j.Lines, err = pgx.CollectRows(rows, pgx.RowToStructByPos[PostedLine])
	return j, err
}

// NextNumber takes the next number of a series, e.g. JRN-2026-000001. There are no gaps:
// others wait until this transaction ends, and a failed one gives its number back.
func NextNumber(c *api.Ctx, series string) (string, error) {
	var n int64
	err := c.Tx.QueryRow(c, `
		INSERT INTO number_series (tenant_id, company_id, series, last) VALUES ($1, $2, $3, 1)
		ON CONFLICT (tenant_id, company_id, series) DO UPDATE SET last = number_series.last + 1 RETURNING last`,
		c.User.TenantID, c.CompanyID, series).Scan(&n)
	return fmt.Sprintf("%s-%06d", series, n), err
}
