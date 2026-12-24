package accounting

import (
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"erp/internal/ledger"
	"erp/internal/shared/api"
	"erp/internal/shared/crud"
)

// Recurring makes a journal draft every so many months, such as the monthly rent. It only
// makes drafts: a person posts them, so a closed period or an old account blocks nothing.
type Recurring struct {
	ID string `json:"id" db:"id"`
	RecurringInput
	Made      int       `json:"made" db:"made"`
	NextDate  string    `json:"next_date" db:"next_date"`
	CreatedAt time.Time `json:"created_at" db:"created_at"`
	UpdatedAt time.Time `json:"updated_at" db:"updated_at"`
}

type RecurringInput struct {
	Description string        `json:"description" db:"description"`
	Lines       []ledger.Line `json:"lines" db:"lines"`
	StartDate   string        `json:"start_date" db:"start_date"`
	EveryMonths int           `json:"every_months" db:"every_months"`
	EndDate     *string       `json:"end_date" db:"end_date"`
	Active      bool          `json:"active" db:"active"`
}

func (in *RecurringInput) Validate() error {
	draft := DraftInput{Date: in.StartDate, Description: in.Description, Lines: in.Lines}
	if err := draft.Validate(); err != nil {
		return err
	}
	in.Description, in.Lines = draft.Description, draft.Lines
	f := api.Fields{}
	f.Check(in.Description != "", "description", "must not be empty")
	f.Check(in.EveryMonths >= 1 && in.EveryMonths <= 12, "every_months", "must be 1 to 12")
	if in.EndDate != nil {
		_, ok := ledger.ParseDate(*in.EndDate)
		f.Check(ok && *in.EndDate >= in.StartDate, "end_date", "must be a date on or after start_date")
	}
	return f.Err()
}

var recurring = &crud.Store[Recurring, RecurringInput, *RecurringInput]{
	Entity: "recurring_journal", Table: "recurring_journals", Order: "next_date", Search: []string{"description"}, Filters: []string{"active"},
	Defaults: RecurringInput{EveryMonths: 1, Active: true},
	OnCreate: func(_ *api.Ctx, in RecurringInput) error { // an old start would make a pile of old drafts
		start, ok := ledger.ParseDate(in.StartDate)
		f := api.Fields{}
		f.Check(!ok || start.After(time.Now().AddDate(-1, 0, 0)), "start_date", "must not be more than a year ago")
		return f.Err()
	},
	OnUpdate: func(_ *api.Ctx, old, new RecurringInput) error {
		f := api.Fields{}
		f.Check(old.StartDate == new.StartDate, "start_date", "cannot change; make another recurring journal instead")
		f.Check(old.EveryMonths == new.EveryMonths, "every_months", "cannot change; make another recurring journal instead")
		return f.Err()
	},
}

// makeRecurringDrafts makes every draft that is due, also those of days the server was down.
func makeRecurringDrafts(c *api.Ctx, day string) error {
	for {
		var id, date string
		err := c.Tx.QueryRow(c, `
			SELECT id::text, next_date::text FROM recurring_journals
			WHERE company_id = $1 AND active AND next_date <= $2::date AND (end_date IS NULL OR next_date <= end_date)
			ORDER BY next_date, id LIMIT 1 FOR UPDATE`, c.CompanyID, day).Scan(&id, &date)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		r, err := recurring.Get(c, id)
		if err != nil {
			return err
		}
		if _, err := drafts.Create(c, DraftInput{Date: date, Description: r.Description, Lines: r.Lines}, nil); err != nil {
			return err
		}
		if _, err := c.Tx.Exec(c, `UPDATE recurring_journals SET made = made + 1 WHERE id = $1`, id); err != nil {
			return err
		}
	}
}
