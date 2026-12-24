// Package employees is the basic module Employee Management: the private data and the
// employment contracts of the core's employees.
package employees

import (
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/text/unicode/norm"

	"erp/internal/db"
	"erp/internal/employee"
	"erp/internal/platform"
	"erp/internal/shared/api"
	"erp/internal/shared/crud"
	"erp/internal/shared/secret"
)

var Plugin = platform.Plugin{Key: "employees", Name: "Employee Management", Standard: true, Register: register}

// Private is one-to-one with an employee and has the employee's id.
type Private struct {
	ID string `json:"id" db:"id"`
	PrivateInput
	CreatedAt time.Time `json:"created_at" db:"created_at"`
	UpdatedAt time.Time `json:"updated_at" db:"updated_at"`
}

type PrivateInput struct {
	IDNumber    *secret.Text `json:"id_number" db:"id_number"`
	BankAccount *secret.Text `json:"bank_account" db:"bank_account"`
}

func (in *PrivateInput) Validate() error {
	f := api.Fields{}
	check := func(v *secret.Text, field string) {
		if v != nil {
			*v = secret.Text(strings.TrimSpace(string(*v)))
			f.Check(*v != "" && len(*v) <= 100, field, "must be 1 to 100 characters or null")
		}
	}
	check(in.IDNumber, "id_number")
	f.Check(in.IDNumber == nil || normalNumber(*in.IDNumber) != "", "id_number", "must have a letter or a digit")
	check(in.BankAccount, "bank_account")
	return f.Err()
}

var private = &crud.Store[Private, PrivateInput, *PrivateInput]{
	Entity: employee.PrivateEntity, Table: "employee_private", CompanyScoped: true,
	Derived: func(c *api.Ctx, in PrivateInput) (map[string]any, error) {
		hash, err := numberHash(c.User.TenantID, c.CompanyID, in.IDNumber)
		return map[string]any{"id_number_hash": hash}, err
	},
}

// normalNumber is the form in which ID numbers are compared: only letters and digits, in upper
// case. NFKC turns full-width and other variants into the plain character.
// shortcut: digits of other scripts (Arabic, Thai) and look-alike letters (Cyrillic) stay different, and a typed label ("NIK 3171...") counts as part of the number; map them when such numbers are typed.
func normalNumber(number secret.Text) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		return -1
	}, strings.ToUpper(norm.NFKC.String(string(number))))
}

// numberHash finds duplicates within one company; the same number elsewhere has another hash.
// The parts cannot run into each other: the ids are UUIDs and the number has no line breaks.
func numberHash(tenantID, companyID string, number *secret.Text) ([]byte, error) {
	if number == nil {
		return nil, nil
	}
	return secret.Fingerprint(numberHashInput(tenantID, companyID, *number))
}

func numberHashInput(tenantID, companyID string, number secret.Text) []byte {
	return []byte(strings.Join([]string{"employee_private.id_number", tenantID, companyID, normalNumber(number)}, "\n"))
}

// erp reencrypt moves the private data to a new key and makes the hash again with it.
func init() {
	key := []string{"tenant_id", "company_id", "id"}
	db.RegisterEncrypted(db.EncryptedColumn{Table: "employee_private", Column: "id_number", Key: key,
		Place: db.CrudPlace("employee_private", "id_number"), Hash: "id_number_hash",
		MakeHash: func(key []string, plain []byte, version byte) ([]byte, error) {
			return secret.FingerprintWith(version, numberHashInput(key[0], key[1], secret.Text(plain)))
		}})
	db.RegisterEncrypted(db.EncryptedColumn{Table: "employee_private", Column: "bank_account", Key: key,
		Place: db.CrudPlace("employee_private", "bank_account")})
}

// explain tells a duplicate ID number from an employee who already has private data.
func explain(out *Private, err error) (any, error) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.ConstraintName == "employee_private_id_number_hash_key" {
		return nil, &api.Error{Status: http.StatusConflict, Code: "duplicate", Message: "a record with the same unique value already exists",
			Fields: api.Fields{"id_number": "another employee of this company has this number"}}
	}
	return out, err
}

// checkNew refuses an employee who does not exist in this company or already has private data.
// It must come before the insert, where PostgreSQL may report a duplicate ID number first: then
// anyone could test numbers without saving anything. The lock is the one the foreign key takes.
func checkNew(c *api.Ctx, id string) error {
	var exists bool
	err := c.Tx.QueryRow(c, `SELECT true FROM employees WHERE id = $1 AND company_id = $2 FOR KEY SHARE`, id, c.CompanyID).Scan(&exists)
	if errors.Is(err, pgx.ErrNoRows) {
		return api.InvalidReference()
	}
	if err != nil {
		return err
	}
	err = c.Tx.QueryRow(c, `SELECT EXISTS (SELECT 1 FROM employee_private WHERE id = $1 AND company_id = $2)`, id, c.CompanyID).Scan(&exists)
	if err == nil && exists {
		return api.Conflict("duplicate", "this employee already has private data")
	}
	return err
}

func register(r *api.Router) {
	// Not private.Register: there is no list, and the id in the path is the employee's.
	add := func(method, verb string, status int, do func(c *api.Ctx, id string) (any, error)) {
		r.Handle(api.Route{Method: method, Path: "/v1/companies/{company}/employees/{id}/private",
			Permission: private.Entity + "." + verb, Scope: api.Company, Status: status,
			Do: func(c *api.Ctx) (any, error) {
				id, err := c.ID()
				if err != nil {
					return nil, err
				}
				return do(c, id)
			}})
	}
	add("GET", "read", 0, func(c *api.Ctx, id string) (any, error) { return private.Get(c, id) })
	add("POST", "create", http.StatusCreated, func(c *api.Ctx, id string) (any, error) {
		var in PrivateInput
		if err := c.Decode(&in); err != nil {
			return nil, err
		}
		if err := in.Validate(); err != nil {
			return nil, err
		}
		if err := checkNew(c, id); err != nil {
			return nil, err
		}
		return explain(private.Create(c, in, map[string]any{"id": id}))
	})
	add("PATCH", "update", 0, func(c *api.Ctx, id string) (any, error) {
		if err := c.Require(private.Entity + ".read"); err != nil { // the answer is the whole record
			return nil, err
		}
		return explain(private.UpdateFromBody(c, id))
	})
	add("DELETE", "delete", 0, func(c *api.Ctx, id string) (any, error) { return nil, private.Delete(c, id) })

	r.Handle(api.Route{Method: "GET", Path: "/v1/my/employees/{id}/private", Scope: api.Member, NeedsMFA: true,
		CompanyOf: ownCompany,
		Do:        func(c *api.Ctx) (any, error) { return private.Get(c, c.Request.PathValue("id")) }})

	registerContracts(r)
}

// ownCompany returns the company of employee {id} if that is the caller, else not found.
func ownCompany(c *api.Ctx) (company string, err error) {
	id, err := c.ID()
	if err != nil {
		return "", err
	}
	if err := db.OpenCompanies(c, c.Tx); err != nil {
		return "", err
	}
	err = c.Tx.QueryRow(c, `SELECT company_id::text FROM employees WHERE id = $1 AND member_id = $2`,
		id, c.User.MemberID).Scan(&company)
	return company, err
}
