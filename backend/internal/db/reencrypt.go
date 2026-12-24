package db

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"erp/internal/shared/secret"
)

// EncryptedColumn is a bytea column sealed with package secret.
type EncryptedColumn struct {
	Table, Column string
	Key           []string // the primary key
	Place         string   // SQL for the place the value was sealed with
	// Hash is a column with a secret.Fingerprint of the value, for a unique constraint.
	// MakeHash makes it again from the key of the row, the plain value and a key version.
	Hash     string
	MakeHash func(key []string, plain []byte, version byte) ([]byte, error)
}

// Encrypted lists every encrypted column, so that erp reencrypt can move it to a new key.
// Its tables need the maintenance policy (see 00009). Plugins add theirs with
// RegisterEncrypted. TestEveryByteaColumnIsKnown (internal/server) fails when a bytea
// column is in none of Encrypted, Fingerprints and PlainBytea.
var Encrypted = []EncryptedColumn{
	{Table: "account_mfa", Column: "secret", Key: []string{"account_id"}, Place: `'account_mfa:' || account_id`},
	{Table: "idempotency_keys", Column: "response", Key: []string{"tenant_id", "member_id", "key"},
		Place: `'idempotency_keys:' || tenant_id || ':' || member_id || ':' || key`},
}

// RegisterEncrypted adds a column of a plugin to Encrypted. Call it from an init function.
func RegisterEncrypted(c EncryptedColumn) { Encrypted = append(Encrypted, c) }

// CrudPlace is the SQL for the place crud.Store seals secret.Text with: table, column,
// tenant and record id.
func CrudPlace(table, column string) string {
	return fmt.Sprintf(`'%s:%s:' || tenant_id || ':' || id`, table, column)
}

// Fingerprints are made with the data key but cannot be made again without the original
// data. They stay readable while the key they were made with is loaded.
var Fingerprints = []string{"idempotency_keys.request_hash"}

// PlainBytea are bytea columns that do not depend on the data key.
var PlainBytea = []string{"sessions.token_hash", "password_resets.token_hash", "invitations.token_hash"}

// ReencryptResult counts the values of one column.
type ReencryptResult struct {
	Name      string       // table.column
	Versions  map[byte]int // values per key version, before the run
	Resealed  int          // values that were (or, in a dry run, would be) encrypted again
	Remaining int          // values that still use an older key afterwards
	Note      string
}

// Reencrypt moves every encrypted value to the current key of package secret, batch by
// batch. Each batch commits on its own, so the command can stop at any time and continue
// where it was. With dryRun it opens every value, also those on the current key, and
// writes nothing: a check that the loaded keys read everything, e.g. after a restore.
// Connect as the table owner.
func Reencrypt(ctx context.Context, pool *pgxpool.Pool, dryRun bool, batch int) ([]ReencryptResult, error) {
	current := secret.Version()
	if current == 0 {
		return nil, fmt.Errorf("no data key loaded")
	}
	if batch < 1 {
		batch = 500
	}
	if err := CanReachEncrypted(ctx, pool); err != nil {
		return nil, err
	}
	var results []ReencryptResult
	for _, c := range Encrypted {
		r := ReencryptResult{Name: c.Table + "." + c.Column}
		var err error
		if r.Versions, err = versions(ctx, pool, c.Table, fmt.Sprintf(`get_byte(%s, 0)`, c.Column), c.Column); err != nil {
			return results, fmt.Errorf("%s: %w", r.Name, err)
		}
		if r.Resealed, err = reseal(ctx, pool, c, current, dryRun, batch); err != nil {
			return results, fmt.Errorf("%s: %w", r.Name, err)
		}
		after, err := versions(ctx, pool, c.Table, fmt.Sprintf(`get_byte(%s, 0)`, c.Column), c.Column)
		if err != nil {
			return results, fmt.Errorf("%s: %w", r.Name, err)
		}
		for v, n := range after {
			if v != current {
				r.Remaining += n
			}
		}
		results = append(results, r)
	}
	for _, name := range Fingerprints {
		table, column, _ := strings.Cut(name, ".")
		r := ReencryptResult{Name: name}
		var err error
		r.Versions, err = versions(ctx, pool, table,
			fmt.Sprintf(`CASE WHEN length(%[1]s) = 33 THEN get_byte(%[1]s, 0) ELSE 1 END`, column), column)
		if err != nil {
			return results, fmt.Errorf("%s: %w", name, err)
		}
		for v, n := range r.Versions {
			if v != current {
				r.Remaining += n
			}
		}
		if r.Remaining > 0 {
			r.Note = "cannot be made again; keep the older keys loaded until these Idempotency-Keys expire after 7 days"
		}
		results = append(results, r)
	}
	return results, nil
}

// CanReachEncrypted fails unless the connected role sees every row of the tables in
// Encrypted and Fingerprints: through a maintenance policy that applies to it, or because it
// bypasses Row Level Security. Without it the tables only look empty, and a key replacement
// would seem finished while values still need the old key.
func CanReachEncrypted(ctx context.Context, pool *pgxpool.Pool) error {
	tables := []string{}
	for _, c := range Encrypted {
		tables = append(tables, c.Table)
	}
	for _, name := range Fingerprints {
		table, _, _ := strings.Cut(name, ".")
		tables = append(tables, table)
	}
	slices.Sort(tables)
	rows, err := pool.Query(ctx, `
		SELECT t FROM unnest($1::text[]) t
		WHERE NOT EXISTS (
			SELECT 1 FROM pg_roles r WHERE r.rolname = current_user AND (r.rolsuper OR r.rolbypassrls))
		  AND NOT EXISTS (
			SELECT 1 FROM pg_class c JOIN pg_policy p ON p.polrelid = c.oid
			WHERE c.relnamespace = 'public'::regnamespace AND c.relname = t AND p.polname = 'maintenance'
			  AND (0 = ANY (p.polroles) OR EXISTS (
				SELECT 1 FROM pg_roles r WHERE r.rolname = current_user AND r.oid = ANY (p.polroles))))`,
		slices.Compact(tables))
	if err != nil {
		return err
	}
	missing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return fmt.Errorf("cannot see the rows of %s: no maintenance policy for this role; run erp migrate first, and connect as the table owner (MIGRATE_DATABASE_URL)",
			strings.Join(missing, ", "))
	}
	return nil
}

func versions(ctx context.Context, pool *pgxpool.Pool, table, version, column string) (map[byte]int, error) {
	out := map[byte]int{}
	err := With(ctx, pool, Maintenance, "on", func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT %s, count(*) FROM %s WHERE %s IS NOT NULL GROUP BY 1`, version, table, column))
		if err != nil {
			return err
		}
		var v int32
		var n int
		_, err = pgx.ForEachRow(rows, []any{&v, &n}, func() error {
			out[byte(v)] = n
			return nil
		})
		return err
	})
	return out, err
}

// reseal walks the rows in key order, so a dry run, which changes nothing, still ends.
func reseal(ctx context.Context, pool *pgxpool.Pool, c EncryptedColumn, current byte, dryRun bool, batch int) (int, error) {
	key := make([]string, len(c.Key))
	for i, k := range c.Key {
		key[i] = k + "::text"
	}
	keyList := "(" + strings.Join(key, ", ") + ")"
	params := make([]string, len(c.Key))
	match := make([]string, len(c.Key))
	for i, k := range c.Key {
		params[i] = fmt.Sprintf("$%d", i+2)
		match[i] = fmt.Sprintf("%s::text = $%d", k, i+3)
	}
	todoOnly, lock := fmt.Sprintf(`get_byte(%s, 0) <> $1`, c.Column), "FOR UPDATE"
	if dryRun {
		todoOnly, lock = "$1::int IS NOT NULL", "" // every value
	}
	hash := "NULL::bytea"
	if c.Hash != "" {
		hash = c.Hash
	}
	sel := fmt.Sprintf(`SELECT %s, %s, %s, %s FROM %s
		WHERE %s IS NOT NULL AND %s AND %s > (%s)
		ORDER BY %s LIMIT %d %s`,
		strings.Join(key, ", "), c.Place, c.Column, hash, c.Table,
		c.Column, todoOnly, keyList, strings.Join(params, ", "), keyList, batch, lock)
	set := fmt.Sprintf(`%s = $1`, c.Column)
	if c.Hash != "" {
		// $2 is the new hash; the key moves one place on.
		set += fmt.Sprintf(`, %s = $%d`, c.Hash, len(c.Key)+3)
	}
	upd := fmt.Sprintf(`UPDATE %s SET %s WHERE %s = $2 AND %s`, c.Table, set, c.Column, strings.Join(match, " AND "))

	last := make([]string, len(c.Key)) // "" sorts before every key
	resealed := 0
	for {
		n := 0
		err := With(ctx, pool, Maintenance, "on", func(tx pgx.Tx) error {
			args := []any{int32(current)}
			for _, v := range last {
				args = append(args, v)
			}
			rows, err := tx.Query(ctx, sel, args...)
			if err != nil {
				return err
			}
			type row struct {
				key          []string
				place        string
				sealed, hash []byte
			}
			var todo []row
			for rows.Next() {
				vals, err := rows.Values()
				if err != nil {
					return err
				}
				r := row{place: vals[len(c.Key)].(string), sealed: vals[len(c.Key)+1].([]byte)}
				r.hash, _ = vals[len(c.Key)+2].([]byte)
				for i := range c.Key {
					r.key = append(r.key, vals[i].(string))
				}
				todo = append(todo, r)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			for _, r := range todo {
				last = r.key
				n++
				plain, err := secret.Open(r.sealed, r.place)
				if err != nil {
					return fmt.Errorf("row %v: %w", r.key, err)
				}
				if c.MakeHash != nil && r.hash != nil {
					// The hash must match the value, made with the key the value was sealed with.
					want, err := c.MakeHash(r.key, plain, r.sealed[0])
					if err != nil {
						return fmt.Errorf("row %v: %w", r.key, err)
					}
					if !bytes.Equal(want, r.hash) {
						return fmt.Errorf("row %v: %s does not match %s", r.key, c.Hash, c.Column)
					}
				}
				if r.sealed[0] == current {
					continue
				}
				resealed++
				if dryRun {
					continue
				}
				fresh, err := secret.Seal(plain, r.place)
				if err != nil {
					return fmt.Errorf("row %v: %w", r.key, err)
				}
				args := []any{fresh, r.sealed}
				for _, k := range r.key {
					args = append(args, k)
				}
				if c.MakeHash != nil {
					hash, err := c.MakeHash(r.key, plain, current)
					if err != nil {
						return fmt.Errorf("row %v: %w", r.key, err)
					}
					args = append(args, hash)
				}
				if _, err := tx.Exec(ctx, upd, args...); err != nil {
					return fmt.Errorf("row %v: %w", r.key, err)
				}
			}
			return nil
		})
		if err != nil {
			return resealed, err
		}
		if n < batch {
			return resealed, nil
		}
	}
}
