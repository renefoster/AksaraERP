package db_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"erp/internal/db"
	"erp/internal/shared/secret"
)

func TestReencrypt(t *testing.T) {
	ctx := t.Context()
	one := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	two := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32))
	if err := secret.SetKey(one); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { secret.SetKey(one) })

	// Other tests store placeholders; give them real values of key 1.
	err := db.With(ctx, owner, db.Maintenance, "on", func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT account_id::text FROM account_mfa`)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		for _, id := range ids {
			sealed, _ := secret.Seal([]byte("x"), "account_mfa:"+id)
			if _, err := tx.Exec(ctx, `UPDATE account_mfa SET secret = $2 WHERE account_id = $1`, id, sealed); err != nil {
				return err
			}
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	// Rows of two tenants and two accounts, all sealed with key 1.
	request := []byte("POST /v1/x\n{}")
	var accounts, members []string
	for i, tenant := range []string{tenantA, tenantB} {
		email := []string{"rekey-a@example.com", "rekey-b@example.com"}[i]
		var account, member string
		err := db.With(ctx, owner, db.Email, email, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `INSERT INTO accounts (email, name) VALUES ($1, 'K') RETURNING id::text`, email).Scan(&account)
		})
		if err != nil {
			t.Fatal(err)
		}
		mfa, _ := secret.Seal([]byte("totp-"+account), "account_mfa:"+account)
		err = db.With(ctx, owner, db.Account, account, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO account_mfa (account_id, secret, confirmed) VALUES ($1, $2, true)`, account, mfa)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		hash, _ := secret.Fingerprint(request)
		err = db.With(ctx, owner, db.Tenant, tenant, func(tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `INSERT INTO members (tenant_id, account_id) VALUES ($1, $2) RETURNING id::text`,
				tenant, account).Scan(&member); err != nil {
				return err
			}
			for _, key := range []string{"k1", "k2", "k3"} {
				answer, _ := secret.Seal([]byte(`{"key":"`+key+`"}`), "idempotency_keys:"+tenant+":"+member+":"+key)
				if _, err := tx.Exec(ctx, `INSERT INTO idempotency_keys (tenant_id, member_id, key, request_hash, response)
					VALUES ($1, $2, $3, $4, $5)`, tenant, member, key, hash, answer); err != nil {
					return err
				}
			}
			// Still running: no answer yet.
			_, err := tx.Exec(ctx, `INSERT INTO idempotency_keys (tenant_id, member_id, key, request_hash) VALUES ($1, $2, 'open', $3)`,
				tenant, member, hash)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		accounts, members = append(accounts, account), append(members, member)
	}

	if err := secret.SetKeys(two, 2, "1:"+one); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{}
	for _, c := range []string{"account_mfa.secret", "idempotency_keys.response"} {
		table, column, _ := strings.Cut(c, ".")
		err := db.With(ctx, owner, db.Maintenance, "on", func(tx pgx.Tx) error {
			var n int
			err := tx.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE `+column+` IS NOT NULL`).Scan(&n)
			want[c] = n
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if want["account_mfa.secret"] < 2 || want["idempotency_keys.response"] < 6 {
		t.Fatalf("rows missing: %v", want)
	}
	check := func(results []db.ReencryptResult, err error, resealed, remaining bool) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range results {
			n, ok := want[r.Name]
			if !ok {
				continue
			}
			if got := r.Resealed; (resealed && got != n) || (!resealed && got != 0) {
				t.Errorf("%s: resealed %d", r.Name, got)
			}
			if got := r.Remaining; (remaining && got != n) || (!remaining && got != 0) {
				t.Errorf("%s: %d values left on older keys", r.Name, got)
			}
		}
	}

	results, err := db.Reencrypt(ctx, owner, true, 2) // small batches cross the tenants
	check(results, err, true, true)
	results, err = db.Reencrypt(ctx, owner, false, 2)
	check(results, err, true, false)
	for _, r := range results {
		if r.Name == "idempotency_keys.request_hash" && (r.Remaining == 0 || r.Note == "") {
			t.Errorf("fingerprints of key 1 not reported: %+v", r)
		}
	}
	results, err = db.Reencrypt(ctx, owner, false, 2) // safe to run again
	check(results, err, false, false)

	// Only key 2 is needed for the sealed values now.
	if err := secret.SetKeys(two, 2, ""); err != nil {
		t.Fatal(err)
	}
	for i, account := range accounts {
		err := db.With(ctx, owner, db.Account, account, func(tx pgx.Tx) error {
			var sealed []byte
			if err := tx.QueryRow(ctx, `SELECT secret FROM account_mfa WHERE account_id = $1`, account).Scan(&sealed); err != nil {
				return err
			}
			got, err := secret.Open(sealed, "account_mfa:"+account)
			if err == nil && string(got) != "totp-"+account {
				t.Errorf("account %d: wrong secret %q", i, got)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		tenant := []string{tenantA, tenantB}[i]
		err = db.With(ctx, owner, db.Tenant, tenant, func(tx pgx.Tx) error {
			var sealed []byte
			if err := tx.QueryRow(ctx, `SELECT response FROM idempotency_keys WHERE member_id = $1 AND key = 'k2'`,
				members[i]).Scan(&sealed); err != nil {
				return err
			}
			got, err := secret.Open(sealed, "idempotency_keys:"+tenant+":"+members[i]+":k2")
			if err == nil && string(got) != `{"key":"k2"}` {
				t.Errorf("tenant %d: wrong answer %q", i, got)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	// The dry run opens every value, so it finds a wrong key even when nothing is old.
	if err := secret.SetKeys(one, 2, ""); err != nil { // the wrong key under version 2
		t.Fatal(err)
	}
	if _, err := db.Reencrypt(ctx, owner, true, 100); err == nil {
		t.Fatal("the dry run did not notice the wrong key")
	}

	// A value that cannot be opened stops the run and names the row; nothing is lost.
	if err := secret.SetKeys(one, 3, "2:"+two); err != nil { // key 3 for this part
		t.Fatal(err)
	}
	err = db.With(ctx, owner, db.Account, accounts[1], func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE account_mfa SET secret = set_byte(secret, 20, get_byte(secret, 20) # 1) WHERE account_id = $1`, accounts[1])
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Reencrypt(ctx, owner, false, 100); err == nil {
		t.Fatal("re-encrypted a damaged value")
	}
	err = db.With(ctx, owner, db.Account, accounts[1], func(tx pgx.Tx) error {
		var v int
		err := tx.QueryRow(ctx, `SELECT get_byte(secret, 0) FROM account_mfa WHERE account_id = $1`, accounts[1]).Scan(&v)
		if err == nil && v != 2 {
			t.Errorf("the damaged value changed to version %d", v)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Without the maintenance policy the encrypted tables look empty, and a run would report
// that nothing needs the old key. It must refuse instead and change nothing.
func TestReencryptRefusesWithoutTheMaintenancePolicy(t *testing.T) {
	ctx := t.Context()
	one := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	two := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32))
	if err := secret.SetKey(one); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { secret.SetKey(one) })

	email := "no-policy@example.com"
	var account string
	err := db.With(ctx, owner, db.Email, email, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `INSERT INTO accounts (email, name) VALUES ($1, 'P') RETURNING id::text`, email).Scan(&account)
	})
	if err != nil {
		t.Fatal(err)
	}
	sealed, _ := secret.Seal([]byte("totp"), "account_mfa:"+account)
	err = db.With(ctx, owner, db.Account, account, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO account_mfa (account_id, secret) VALUES ($1, $2)`, account, sealed)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := owner.Exec(ctx, `DROP POLICY maintenance ON account_mfa`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, err := owner.Exec(context.Background(),
			`CREATE POLICY maintenance ON account_mfa TO erp_owner USING (current_setting('app.maintenance', true) = 'on')`)
		if err != nil {
			t.Error(err)
		}
	})
	if err := secret.SetKeys(two, 2, "1:"+one); err != nil {
		t.Fatal(err)
	}
	for _, dryRun := range []bool{true, false} {
		results, err := db.Reencrypt(ctx, owner, dryRun, 100)
		if err == nil || !strings.Contains(err.Error(), "account_mfa") || len(results) != 0 {
			t.Fatalf("dry run %v: want a refusal that names account_mfa, got %v (%v)", dryRun, err, results)
		}
	}
	err = db.With(ctx, owner, db.Account, account, func(tx pgx.Tx) error {
		var got []byte
		err := tx.QueryRow(ctx, `SELECT secret FROM account_mfa WHERE account_id = $1`, account).Scan(&got)
		if err == nil && !bytes.Equal(got, sealed) {
			t.Error("the value changed")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
