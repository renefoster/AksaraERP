// Package crud gives a module list, get, create, update and delete for one table.
// A module describes its record and input as structs; tenant isolation, company
// scoping, validation, paging and audit come from here.
package crud

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"erp/internal/shared/api"
	"erp/internal/shared/secret"
)

// Input is what a client may write. Validate may also normalize values.
type Input[In any] interface {
	*In
	Validate() error
}

// Store handles one table. T is the record returned to clients, In the writable
// part; both name their columns with `db` tags. The table needs id, tenant_id
// and updated_at, plus company_id when CompanyScoped.
type Store[T any, In any, P Input[In]] struct {
	Entity        string // used in permissions and the audit log
	Table         string
	View          string // read records from this view instead of Table
	CompanyScoped bool
	Order         string                              // SQL, e.g. "code"
	Search        []string                            // columns matched by ?q=
	Filters       []string                            // columns matched by ?column=value
	Defaults      In                                  // starting point for a new record
	OnCreate      func(c *api.Ctx, in In) error       // rules for what clients create
	OnUpdate      func(c *api.Ctx, old, new In) error // rules that compare old and new
	OnDelete      func(old T) error                   // rules that protect a record
	// Derived returns columns computed from the validated input, written with every create and update.
	Derived func(c *api.Ctx, in In) (map[string]any, error)
}

// List is a page of records.
type List[T any] struct {
	Data  []T `json:"data"`
	Total int `json:"total"`
}

// Cond is an extra condition; ? in SQL stands for Arg.
type Cond struct {
	SQL string
	Arg any
}

// Register adds the five standard routes with permissions <entity>.read, .create, .update and .delete.
func (s *Store[T, In, P]) Register(r *api.Router, path string, base api.Route) {
	if hasSecrets[T]() && !api.Sensitive(s.Entity) {
		panic(s.Entity + ": has encrypted columns, so its name must start with \"sensitive.\"; the audit log would show them")
	}
	if base.Scope == api.Company {
		s.CompanyScoped = true
	}
	add := func(method, path, verb string, status int, do func(*api.Ctx) (any, error)) {
		route := base
		route.Method, route.Path, route.Permission, route.Status, route.Do = method, path, s.Entity+"."+verb, status, do
		r.Handle(route)
	}
	withID := func(do func(*api.Ctx, string) (any, error)) func(*api.Ctx) (any, error) {
		return func(c *api.Ctx) (any, error) {
			id, err := c.ID()
			if err != nil {
				return nil, err
			}
			return do(c, id)
		}
	}
	add("GET", path, "read", 0, func(c *api.Ctx) (any, error) { return s.List(c) })
	add("POST", path, "create", http.StatusCreated, func(c *api.Ctx) (any, error) { return s.CreateFromBody(c) })
	add("GET", path+"/{id}", "read", 0, withID(func(c *api.Ctx, id string) (any, error) { return s.Get(c, id) }))
	add("PATCH", path+"/{id}", "update", 0, withID(func(c *api.Ctx, id string) (any, error) { return s.UpdateFromBody(c, id) }))
	add("DELETE", path+"/{id}", "delete", 0, withID(func(c *api.Ctx, id string) (any, error) { return nil, s.Delete(c, id) }))
}

func (s *Store[T, In, P]) List(c *api.Ctx, conds ...Cond) (*List[T], error) {
	limit, offset, err := c.Page()
	if err != nil {
		return nil, err
	}
	query := c.Request.URL.Query()
	if q := query.Get("q"); q != "" && len(s.Search) > 0 {
		cols := strings.Join(s.Search, ", ")
		conds = append(conds, Cond{"strpos(lower(concat_ws(' ', " + cols + ")), lower(?::text)) > 0", q})
	}
	for _, col := range s.Filters {
		if v := query.Get(col); v != "" {
			conds = append(conds, Cond{col + "::text = ?", v})
		}
	}
	where, args := s.where(c, conds...)
	out := &List[T]{}
	if err := c.Tx.QueryRow(c, "SELECT count(*) FROM "+s.source()+where, args...).Scan(&out.Total); err != nil {
		return nil, err
	}
	sql := fmt.Sprintf("SELECT %s FROM %s%s ORDER BY %s, id LIMIT %d OFFSET %d",
		selectList[T](), s.source(), where, s.Order, limit, offset)
	rows, err := c.Tx.Query(c, sql, args...)
	if err != nil {
		return nil, err
	}
	out.Data, err = pgx.CollectRows(rows, scan[T](s.Table, c.User.TenantID))
	return out, err
}

func (s *Store[T, In, P]) Get(c *api.Ctx, id string) (*T, error) {
	return load[T](c, s, s.source(), id, "")
}

func (s *Store[T, In, P]) CreateFromBody(c *api.Ctx) (*T, error) {
	in := s.Defaults
	if err := c.Decode(&in); err != nil {
		return nil, err
	}
	if s.OnCreate != nil {
		if err := s.OnCreate(c, in); err != nil {
			return nil, err
		}
	}
	return s.Create(c, in, nil)
}

// Create validates and inserts a record. extra sets columns that clients cannot write themselves.
func (s *Store[T, In, P]) Create(c *api.Ctx, in In, extra map[string]any) (*T, error) {
	if err := P(&in).Validate(); err != nil {
		return nil, err
	}
	id, _ := extra["id"].(string)
	newID := id == "" && hasSecrets[In]() // sealing needs the id before the insert
	if newID {
		if err := c.Tx.QueryRow(c, "SELECT gen_random_uuid()::text").Scan(&id); err != nil {
			return nil, err
		}
	}
	cols, args, err := values(in, s.Table, c.User.TenantID, id)
	if err != nil {
		return nil, err
	}
	if newID {
		cols, args = append(cols, "id"), append(args, id)
	}
	cols, args = append(cols, "tenant_id"), append(args, c.User.TenantID)
	if s.CompanyScoped {
		cols, args = append(cols, "company_id"), append(args, c.CompanyID)
	}
	for col, v := range extra {
		cols, args = append(cols, col), append(args, v)
	}
	if cols, args, err = s.derive(c, in, cols, args); err != nil {
		return nil, err
	}
	marks := make([]string, len(cols))
	for i := range cols {
		marks[i] = fmt.Sprintf("$%d", i+1)
	}
	sql := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s) RETURNING id::text",
		s.Table, strings.Join(cols, ", "), strings.Join(marks, ", "))
	if err := c.Tx.QueryRow(c, sql, args...).Scan(&id); err != nil {
		return nil, err
	}
	out, err := s.Get(c, id)
	if err != nil {
		return nil, err
	}
	return out, c.Audit("create", s.Entity, id, nil, out)
}

// UpdateFromBody changes only the fields present in the request body. The client must
// have seen the latest version, see api.Ctx.CheckVersion.
func (s *Store[T, In, P]) UpdateFromBody(c *api.Ctx, id string) (*T, error) {
	old, err := load[In](c, s, s.Table, id, " FOR UPDATE")
	if err != nil {
		return nil, err
	}
	var version time.Time
	if err := c.Tx.QueryRow(c, "SELECT updated_at FROM "+s.Table+" WHERE id = $1", id).Scan(&version); err != nil {
		return nil, err
	}
	if err := c.CheckVersion(version); err != nil {
		return nil, err
	}
	before, err := s.Get(c, id)
	if err != nil {
		return nil, err
	}
	in, err := load[In](c, s, s.Table, id, "") // a second copy, so decoding cannot change old
	if err != nil {
		return nil, err
	}
	if err := c.Decode(in); err != nil {
		return nil, err
	}
	if err := P(in).Validate(); err != nil {
		return nil, err
	}
	if s.OnUpdate != nil {
		if err := s.OnUpdate(c, *old, *in); err != nil {
			return nil, err
		}
	}
	cols, args, err := values(*in, s.Table, c.User.TenantID, id)
	if err != nil {
		return nil, err
	}
	if cols, args, err = s.derive(c, *in, cols, args); err != nil {
		return nil, err
	}
	for i, col := range cols {
		cols[i] = fmt.Sprintf("%s = $%d", col, i+1)
	}
	sql := fmt.Sprintf("UPDATE %s SET %s, updated_at = now() WHERE id = $%d", s.Table, strings.Join(cols, ", "), len(args)+1)
	if _, err := c.Tx.Exec(c, sql, append(args, id)...); err != nil {
		return nil, err
	}
	after, err := s.Get(c, id)
	if err != nil {
		return nil, err
	}
	return after, c.Audit("update", s.Entity, id, before, after)
}

// derive adds the Derived columns to the columns to write.
func (s *Store[T, In, P]) derive(c *api.Ctx, in In, cols []string, args []any) ([]string, []any, error) {
	if s.Derived == nil {
		return cols, args, nil
	}
	derived, err := s.Derived(c, in)
	for col, v := range derived {
		cols, args = append(cols, col), append(args, v)
	}
	return cols, args, err
}

// Delete removes a record that nothing refers to. Used records are switched off with active = false.
func (s *Store[T, In, P]) Delete(c *api.Ctx, id string) error {
	before, err := s.Get(c, id)
	if err != nil {
		return err
	}
	if s.OnDelete != nil {
		if err := s.OnDelete(*before); err != nil {
			return err
		}
	}
	if _, err := c.Tx.Exec(c, "DELETE FROM "+s.Table+" WHERE id = $1", id); err != nil {
		if api.IsDBCode(err, "23503") {
			return api.Conflict("in_use", "this record is in use and cannot be deleted")
		}
		return err
	}
	return c.Audit("delete", s.Entity, id, before, nil)
}

func (s *Store[T, In, P]) source() string {
	if s.View != "" {
		return s.View
	}
	return s.Table
}

func (s *Store[T, In, P]) where(c *api.Ctx, conds ...Cond) (string, []any) {
	if s.CompanyScoped {
		conds = append(conds, Cond{"company_id = ?", c.CompanyID})
	}
	if len(conds) == 0 {
		return "", nil
	}
	parts, args := make([]string, len(conds)), make([]any, len(conds))
	for i, cond := range conds {
		parts[i], args[i] = strings.Replace(cond.SQL, "?", fmt.Sprintf("$%d", i+1), 1), cond.Arg
	}
	return " WHERE " + strings.Join(parts, " AND "), args
}

func load[R, T, In any, P Input[In]](c *api.Ctx, s *Store[T, In, P], from, id, suffix string) (*R, error) {
	where, args := s.where(c, Cond{"id = ?", id})
	rows, err := c.Tx.Query(c, "SELECT "+selectList[R]()+" FROM "+from+where+suffix, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectExactlyOneRow(rows, pgx.RowToFunc[*R](func(row pgx.CollectableRow) (*R, error) {
		out, err := scan[R](s.Table, c.User.TenantID)(row)
		return &out, err
	}))
}

func columns[T any]() (fields []reflect.StructField) {
	for _, f := range reflect.VisibleFields(reflect.TypeFor[T]()) {
		if col := f.Tag.Get("db"); col != "" && col != "-" {
			fields = append(fields, f)
		}
	}
	return fields
}

func isSecret(f reflect.StructField) bool {
	return f.Type == reflect.TypeFor[secret.Text]() || f.Type == reflect.TypeFor[*secret.Text]()
}

func hasSecrets[T any]() bool { return slices.ContainsFunc(columns[T](), isSecret) }

// place is where a sealed value belongs. Renaming a table or column makes its values unreadable.
func place(table, col, tenantID, id string) string {
	return strings.Join([]string{table, col, tenantID, id}, ":")
}

// selectList reads strings as text, so uuid and char columns fit Go strings. It ends with
// the record id, which scan needs also when T has none.
func selectList[T any]() string {
	var cols []string
	for _, f := range columns[T]() {
		col := f.Tag.Get("db")
		if f.Type == reflect.TypeFor[string]() || f.Type == reflect.TypeFor[*string]() {
			col += "::text AS " + col
		}
		cols = append(cols, col)
	}
	return strings.Join(append(cols, "id::text AS record_id"), ", ")
}

// scan reads a row of selectList[T] and opens its encrypted columns.
func scan[T any](table, tenantID string) pgx.RowToFunc[T] {
	fields := columns[T]()
	return func(row pgx.CollectableRow) (out T, err error) {
		v := reflect.ValueOf(&out).Elem()
		var id string
		targets, sealed := make([]any, len(fields)), make([][]byte, len(fields))
		for i, f := range fields {
			if isSecret(f) {
				targets[i] = &sealed[i]
			} else {
				targets[i] = v.FieldByIndex(f.Index).Addr().Interface()
			}
		}
		if err := row.Scan(append(targets, &id)...); err != nil {
			return out, err
		}
		for i, f := range fields {
			nullable := f.Type.Kind() == reflect.Pointer
			if !isSecret(f) || nullable && sealed[i] == nil {
				continue
			}
			at := place(table, f.Tag.Get("db"), tenantID, id)
			plain, err := secret.Open(sealed[i], at)
			if err != nil {
				return out, fmt.Errorf("open %s: %w", at, err)
			}
			text := secret.Text(plain)
			if nullable {
				v.FieldByIndex(f.Index).Set(reflect.ValueOf(&text))
			} else {
				v.FieldByIndex(f.Index).Set(reflect.ValueOf(text))
			}
		}
		return out, nil
	}
}

// values returns the columns to write, with the encrypted ones sealed for this record.
func values[In any](in In, table, tenantID, id string) (cols []string, args []any, err error) {
	v := reflect.ValueOf(in)
	for _, f := range columns[In]() {
		col, arg := f.Tag.Get("db"), v.FieldByIndex(f.Index).Interface()
		if isSecret(f) {
			text, ok := arg.(secret.Text)
			if p, _ := arg.(*secret.Text); p != nil {
				text, ok = *p, true
			}
			arg = nil
			if ok {
				if arg, err = secret.Seal([]byte(text), place(table, col, tenantID, id)); err != nil {
					return nil, nil, err
				}
			}
		}
		cols, args = append(cols, col), append(args, arg)
	}
	return cols, args, nil
}
