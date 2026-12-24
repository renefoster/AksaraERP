package server_test

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"erp/internal/db"
	"erp/internal/platform"
)

// authenticator is the app on the phone, written apart from the server's code.
func authenticator(secret string) (code string) {
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil {
		panic(err)
	}
	h := hmac.New(sha1.New, key)
	binary.Write(h, binary.BigEndian, time.Now().Unix()/30)
	sum := h.Sum(nil)
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(sum[sum[19]&15:])&0x7fffffff%1000000)
}

func wrongCode(secret string) string {
	return string('0'+(authenticator(secret)[0]-'0'+5)%10) + authenticator(secret)[1:]
}

func (c client) enableMFA() (secret string) {
	c.t.Helper()
	secret = c.call(200, "POST", "/v1/me/mfa", obj{"password": password})["secret"].(string)
	c.call(204, "POST", "/v1/me/mfa/confirm", obj{"code": authenticator(secret)})
	return secret
}

// asAccount changes the account's rows directly, as time passing would.
func asAccount(t *testing.T, id, sql string) {
	t.Helper()
	err := db.With(t.Context(), owner, db.Account, id, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), sql)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestTwoFactorLogin(t *testing.T) {
	tn := newTenant(t)
	anyone := client{t: t}
	const path = "/v1/auth/login"
	creds := func(password, code string) obj {
		return obj{"email": tn.ownerEmail, "password": password, "code": code}
	}
	id := tn.call(200, "GET", "/v1/me", nil)["id"].(string)
	nextCode := func() { asAccount(t, id, `UPDATE account_mfa SET last_step = 0`) }
	unlock := func() { asAccount(t, id, `UPDATE account_passwords SET failed_logins = 0, locked_until = NULL`) }

	tn.wantError(409, "mfa_not_started", "POST", "/v1/me/mfa/confirm", obj{"code": "123456"})
	tn.wantError(403, "wrong_credentials", "POST", "/v1/me/mfa", obj{"password": "wrong"})
	started := tn.call(200, "POST", "/v1/me/mfa", obj{"password": password})
	if link := started["url"].(string); !strings.Contains(link, tn.ownerEmail+"?secret="+started["secret"].(string)) {
		t.Fatalf("wrong link: %s", link)
	}
	pending := started["secret"].(string)
	unlock()
	for range 5 {
		tn.wantError(403, "wrong_credentials", "POST", "/v1/me/mfa/confirm", obj{"code": wrongCode(pending)})
	}
	tn.wantError(403, "wrong_credentials", "POST", "/v1/me/mfa/confirm", obj{"code": authenticator(pending)}) // locked
	unlock()
	other := login(t, tn.ownerEmail, tn.id) // not confirmed yet, so no code is needed

	secret := tn.call(200, "POST", "/v1/me/mfa", obj{"password": password})["secret"].(string) // replaces the first secret
	code := authenticator(secret)
	tn.call(204, "POST", "/v1/me/mfa/confirm", obj{"code": code})
	other.wantError(401, "unauthorized", "GET", "/v1/me", nil)
	if tn.call(200, "GET", "/v1/me", nil)["mfa"] != true {
		t.Fatal("two-factor login is not on")
	}
	tn.wantError(409, "mfa_enabled", "POST", "/v1/me/mfa", obj{"password": password})

	anyone.wantError(401, "unauthorized", "POST", path, creds("wrong", "")) // does not tell that a code is needed
	anyone.wantError(401, "mfa_required", "POST", path, creds(password, ""))
	anyone.wantError(401, "unauthorized", "POST", path, creds(password, code)) // used to confirm
	nextCode()
	code = authenticator(secret)
	anyone.call(200, "POST", path, creds(password, code))
	anyone.wantError(401, "unauthorized", "POST", path, creds(password, code)) // works once

	// A correct password must not reset the count of wrong codes.
	nextCode()
	for range 5 {
		anyone.wantError(401, "unauthorized", "POST", path, creds(password, wrongCode(secret)))
		anyone.send("POST", path, nil, creds(password, ""))
	}
	anyone.wantError(401, "unauthorized", "POST", path, creds(password, authenticator(secret))) // locked

	// Reading someone's email is not enough: a reset keeps the second factor and the lockout.
	anyone.call(204, "POST", "/v1/auth/forgot-password", obj{"email": tn.ownerEmail})
	anyone.call(204, "POST", "/v1/auth/reset-password", obj{"token": mailToken(t, tn.ownerEmail), "password": password})
	anyone.wantError(401, "unauthorized", "POST", path, creds(password, authenticator(secret)))
	unlock()
	anyone.wantError(401, "mfa_required", "POST", path, creds(password, ""))
	tn.token = anyone.call(200, "POST", path, creds(password, authenticator(secret)))["token"].(string)

	// A stolen session cannot try codes either.
	nextCode()
	tn.wantError(403, "wrong_credentials", "POST", "/v1/me/mfa/disable", obj{"password": password})
	for range 5 {
		tn.wantError(403, "wrong_credentials", "POST", "/v1/me/mfa/disable", obj{"password": password, "code": wrongCode(secret)})
	}
	good := obj{"password": password, "code": authenticator(secret)}
	tn.wantError(403, "wrong_credentials", "POST", "/v1/me/mfa/disable", good)
	unlock()
	tn.enable(tn.company, "base", "extra")
	salaries := "/v1/companies/" + tn.company + "/salaries"
	tn.call(200, "GET", salaries, nil)
	tn.call(204, "POST", "/v1/me/mfa/disable", obj{"password": password, "code": authenticator(secret)})
	tn.wantError(403, "mfa_required", "GET", salaries, nil)
	login(t, tn.ownerEmail, tn.id)
}

func TestOperatorResetsTwoFactorLogin(t *testing.T) {
	tn := newTenant(t)
	if platform.ResetMFA(t.Context(), owner, tn.ownerEmail) == nil || platform.ResetMFA(t.Context(), owner, "nobody@example.com") == nil {
		t.Fatal("nothing to reset, but no error")
	}
	tn.enableMFA()
	if err := platform.ResetMFA(t.Context(), owner, strings.ToUpper(tn.ownerEmail)); err != nil {
		t.Fatal(err)
	}
	tn.wantError(401, "unauthorized", "GET", "/v1/me", nil)
	login(t, tn.ownerEmail, tn.id)
}

func TestPrivateDataIsEncryptedInTheDatabase(t *testing.T) {
	tn := newTenant(t)
	tn.enable(tn.company, "base", "extra")
	secret := tn.enableMFA()
	path := "/v1/companies/" + tn.company + "/salaries"
	body := obj{"amount": 1, "account_number": "BCA-5551234"}
	first := tn.callWith(key("s"), 201, "POST", path, body)
	again := tn.callWith(key("s"), 201, "POST", path, body)
	if first["id"] != again["id"] || again["account_number"] != "BCA-5551234" || again["note"] != nil {
		t.Fatalf("wrong answers: %v, %v", first, again)
	}
	got := tn.call(200, "PATCH", path+"/"+first["id"].(string), obj{"note": "raise-in-May"})
	if got["account_number"] != "BCA-5551234" || got["note"] != "raise-in-May" {
		t.Fatalf("wrong record: %v", got)
	}

	// Every byte of the tables as a database backup would hold them.
	raw := func(in db.Context, id, table string) (text string) {
		err := db.With(t.Context(), owner, in, id, func(tx pgx.Tx) error {
			if in == db.Tenant {
				if err := db.EnterCompany(t.Context(), tx, tn.company); err != nil {
					return err
				}
			}
			return tx.QueryRow(t.Context(), `SELECT string_agg(t::text, ' ') FROM `+table+` t`).Scan(&text)
		})
		if err != nil || text == "" {
			t.Fatalf("%s: %q, %v", table, text, err)
		}
		return text
	}
	account := tn.call(200, "GET", "/v1/me", nil)["id"].(string)
	plainKey, _ := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	dump := raw(db.Tenant, tn.id, "fake_salaries") + raw(db.Tenant, tn.id, "idempotency_keys") + raw(db.Account, account, "account_mfa")
	for _, private := range []string{"BCA-5551234", "raise-in-May", string(plainKey)} {
		if strings.Contains(dump, private) || strings.Contains(dump, fmt.Sprintf("%x", private)) {
			t.Fatalf("%q is readable in the database", private)
		}
	}
}
