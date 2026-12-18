package accounting

import (
	"fmt"
	"strings"
	"time"

	"erp/internal/ledger"
	"erp/internal/shared/api"
	"erp/internal/shared/crud"
)

// Draft is a journal that is not in the books yet. It may be out of balance. Writing
// drafts and posting them are separate permissions, so one person can check another's work.
type Draft struct {
	ID string `json:"id" db:"id"`
	DraftInput
	CreatedAt time.Time `json:"created_at" db:"created_at"`
	UpdatedAt time.Time `json:"updated_at" db:"updated_at"`
}

type DraftInput struct {
	Date        string        `json:"date" db:"date"`
	Description string        `json:"description" db:"description"`
	Lines       []ledger.Line `json:"lines" db:"lines"`
}

func (in *DraftInput) Validate() error {
	in.Description = strings.TrimSpace(in.Description)
	if in.Lines == nil {
		in.Lines = []ledger.Line{}
	}
	f := api.Fields{}
	_, ok := ledger.ParseDate(in.Date)
	f.Check(ok, "date", "must be a date such as 2026-01-31")
	f.Check(len(in.Description) <= 500, "description", "must be at most 500 characters")
	f.Check(len(in.Lines) <= ledger.MaxLines, "lines", fmt.Sprintf("must be at most %d lines", ledger.MaxLines))
	for i, l := range in.Lines {
		f.Check(ledger.ValidAmount(l.Debit) && ledger.ValidAmount(l.Credit), fmt.Sprintf("lines[%d]", i), "amounts must be positive, with at most two decimals")
	}
	return f.Err()
}

var drafts = &crud.Store[Draft, DraftInput, *DraftInput]{
	Entity: "journal_draft", Table: "journal_drafts", Order: "date DESC", Search: []string{"description"},
}

// postDraft moves a draft into the books. The draft is the source document, so it can
// never be posted twice.
func postDraft(c *api.Ctx) (any, error) {
	id, err := c.ID()
	if err != nil {
		return nil, err
	}
	d, err := drafts.Get(c, id)
	if err != nil {
		return nil, err
	}
	j, err := ledger.Post(c, ledger.Entry{Date: d.Date, Description: d.Description, Source: "manual", SourceID: id, Lines: d.Lines})
	if err != nil {
		return nil, err
	}
	return j, drafts.Delete(c, id)
}
