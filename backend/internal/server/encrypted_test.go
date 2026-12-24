package server_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"erp/internal/db"
	"erp/internal/shared/secret"
)

// Guards every future migration: a bytea column must be known to erp reencrypt. It lives here
// because plugins register their columns, and this package loads every plugin.
func TestEveryByteaColumnIsKnown(t *testing.T) {
	ctx := t.Context()
	rows, err := owner.Query(ctx, `
		SELECT c.relname || '.' || a.attname FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid
		WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p')
		  AND a.atttypid = 'bytea'::regtype AND a.attnum > 0 AND NOT a.attisdropped
		  AND c.relname NOT LIKE 'fake\_%' -- tables of the fake plugins in these tests
		ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	known := slices.Concat(db.Fingerprints, db.PlainBytea)
	for _, c := range db.Encrypted {
		known = append(known, c.Table+"."+c.Column)
		if c.Hash != "" {
			known = append(known, c.Table+"."+c.Hash)
		}
		if (c.Hash == "") != (c.MakeHash == nil) {
			t.Errorf("%s.%s: Hash and MakeHash go together", c.Table, c.Column)
		}
		var ok bool
		err := owner.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_policy WHERE polrelid = $1::regclass AND polname = 'maintenance')`,
			c.Table).Scan(&ok)
		if err != nil || !ok {
			t.Errorf("%s has no maintenance policy, so erp reencrypt cannot reach it (%v)", c.Table, err)
		}
	}
	for _, c := range columns {
		if !slices.Contains(known, c) {
			t.Errorf("bytea column %s: add it to db.Encrypted if it holds sealed values or a hash of them, else to db.Fingerprints or db.PlainBytea", c)
		}
	}
	for _, c := range known {
		if !slices.Contains(columns, c) && !strings.HasPrefix(c, "fake_") {
			t.Errorf("%s is listed for erp reencrypt but does not exist", c)
		}
	}
}

var (
	keyOne = base64.StdEncoding.EncodeToString(make([]byte, 32)) // the key of TestMain
	keyTwo = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
)

// replaceKey makes key 2 current with key 1 still loaded and runs erp reencrypt, as in
// docs/KEY-ROTATION.md. dropOld then unloads key 1. Afterwards everything goes back to key 1,
// so that later tests find hashes made with the key they use.
func replaceKey(t *testing.T) (dropOld func()) {
	t.Helper()
	ctx := context.Background()
	if err := secret.SetKeys(keyTwo, 2, "1:"+keyOne); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := secret.SetKeys(keyOne, 1, "2:"+keyTwo); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Reencrypt(ctx, owner, false, 100); err != nil {
			t.Fatal(err)
		}
		if err := secret.SetKey(keyOne); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := db.Reencrypt(ctx, owner, true, 100); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if _, err := db.Reencrypt(ctx, owner, false, 7); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := secret.SetKeys(keyTwo, 2, ""); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEmployeePrivateDataSurvivesANewKey(t *testing.T) {
	const idNumber, bank = "3171-NEW-KEY", "BCA-5550001"
	tn := newTenant(t)
	tn.enableMFA()
	path := "/v1/companies/" + tn.company + "/employees"
	jkt := tn.branch(tn.company, "JKT")
	ani := tn.call(201, "POST", path, obj{"name": "Ani", "position": "Cashier", "branch_id": jkt})["id"].(string)
	budi := tn.call(201, "POST", path, obj{"name": "Budi", "position": "Cashier", "branch_id": jkt})["id"].(string)
	tn.call(201, "POST", path+"/"+ani+"/private", obj{"id_number": idNumber, "bank_account": bank})

	dropOld := replaceKey(t)
	dropOld() // everything must now be readable with key 2 alone
	got := tn.call(200, "GET", path+"/"+ani+"/private", nil)
	if got["id_number"] != idNumber || got["bank_account"] != bank {
		t.Fatalf("private data changed: %v", got)
	}
	// The hash was made again with key 2, so the same number is still refused.
	tn.wantError(409, "duplicate", "POST", path+"/"+budi+"/private", obj{"id_number": "3171 new key"})
	tn.call(201, "POST", path+"/"+budi+"/private", obj{"id_number": "3171-OTHER"})

	err := db.With(t.Context(), owner, db.Maintenance, "on", func(tx pgx.Tx) error {
		var versions []int32
		rows, err := tx.Query(t.Context(), `SELECT DISTINCT get_byte(id_number, 0) FROM employee_private WHERE id_number IS NOT NULL`)
		if err == nil {
			versions, err = pgx.CollectRows(rows, pgx.RowTo[int32])
		}
		if err == nil && !slices.Equal(versions, []int32{2}) {
			t.Errorf("values on keys %v", versions)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
