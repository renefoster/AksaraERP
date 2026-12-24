package platform

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"erp/internal/db"
	"erp/internal/shared/api"
	mailer "erp/internal/shared/mail"
)

const (
	sessionLife    = 24 * time.Hour
	resetLife      = time.Hour
	maxLoginFails  = 5
	lockoutMinutes = 15
)

// identity implements api.Identity.
type identity struct{}

// Identity tells the router who is calling.
var Identity api.Identity = identity{}

func (identity) Authenticate(ctx context.Context, tx pgx.Tx, accountID, secret string) (*api.Principal, error) {
	p := &api.Principal{Actor: api.ByMember, AccountID: accountID}
	err := tx.QueryRow(ctx, `SELECT id::text, mfa FROM sessions WHERE token_hash = $1 AND expires_at > now()`,
		hashSecret(secret)).Scan(&p.SessionID, &p.MFA)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, api.Unauthorized("the session is invalid or has expired")
	}
	return p, err
}

func (identity) EnterTenant(ctx context.Context, tx pgx.Tx, p *api.Principal, tenantID string) error {
	var active bool
	err := tx.QueryRow(ctx, `
		SELECT m.id::text, t.active FROM members m JOIN tenants t ON t.id = m.tenant_id
		WHERE m.tenant_id = $1 AND m.active`, tenantID).Scan(&p.MemberID, &active)
	if errors.Is(err, pgx.ErrNoRows) {
		return &api.Error{Status: http.StatusForbidden, Code: "not_a_member", Message: "you are not an active member of this tenant"}
	}
	if err != nil {
		return err
	}
	if !active {
		return &api.Error{Status: http.StatusForbidden, Code: "tenant_suspended", Message: "this tenant is suspended"}
	}
	if err := db.Enter(ctx, tx, db.Tenant, tenantID); err != nil {
		return err
	}
	p.TenantID = tenantID
	p.Grants, err = grantsOf(ctx, tx, p.MemberID)
	return err
}

// newToken returns "<id>.<secret>" for the client and the hash to store.
func newToken(id string) (token string, hash []byte, err error) {
	raw := make([]byte, 32)
	if err := readRandom(raw); err != nil {
		return "", nil, fmt.Errorf("generate token: %w", err)
	}
	secret := base64.RawURLEncoding.EncodeToString(raw)
	return id + "." + secret, hashSecret(secret), nil
}

func hashSecret(secret string) []byte {
	h := sha256.Sum256([]byte(secret))
	return h[:]
}

func normalizeEmail(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func checkEmail(f api.Fields, email string) {
	addr, err := mail.ParseAddress(email)
	f.Check(err == nil && addr.Address == email && len(email) <= 254, "email", "must be an email address")
}

func checkName(f api.Fields, name string) {
	f.Check(name != "" && len(name) <= 200, "name", "must be 1 to 200 characters")
}

type session struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (m *module) login(r *http.Request) (any, error) {
	var in struct {
		Email    string `json:"email"`
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if err := api.Decode(r, &in); err != nil {
		return nil, err
	}
	ctx := r.Context()
	release, err := acquireHashing(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	email := normalizeEmail(in.Email)
	var out *session
	var refused *api.Error
	err = db.With(ctx, m.Pool, db.Email, email, func(tx pgx.Tx) error {
		var id string
		err := tx.QueryRow(ctx, `SELECT id::text FROM accounts WHERE email = $1`, email).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			verifyPassword(in.Password, dummyHash)
			refused = errWrongLogin
			return nil
		}
		if err != nil {
			return err
		}
		if err := db.Enter(ctx, tx, db.Account, id); err != nil {
			return err
		}
		mfa, err := checkLogin(ctx, tx, id, in.Password, in.Code)
		if errors.As(err, &refused) {
			return nil // commit, so the failure counts
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE expires_at < now()`); err != nil {
			return err
		}
		token, tokenHash, err := newToken(id)
		if err != nil {
			return err
		}
		out = &session{Token: token, ExpiresAt: time.Now().Add(sessionLife)}
		_, err = tx.Exec(ctx, `INSERT INTO sessions (account_id, token_hash, expires_at, mfa) VALUES ($1, $2, $3, $4)`,
			id, tokenHash, out.ExpiresAt, mfa)
		return err
	})
	if err != nil {
		return nil, err
	}
	if refused != nil {
		return nil, refused
	}
	return out, nil
}

func logout(c *api.Ctx) (any, error) {
	_, err := c.Tx.Exec(c, `DELETE FROM sessions WHERE id = $1`, c.User.SessionID)
	return nil, err
}

type account struct {
	ID        string    `json:"id"`
	Email     string    `json:"email"`
	Name      string    `json:"name"`
	MFA       bool      `json:"mfa"` // two-factor login is on
	CreatedAt time.Time `json:"created_at"`
}

func getMe(c *api.Ctx) (any, error) {
	var a account
	err := c.Tx.QueryRow(c, `
		SELECT id::text, email, name, EXISTS (SELECT 1 FROM account_mfa WHERE confirmed), created_at
		FROM accounts WHERE id = $1`, c.User.AccountID).
		Scan(&a.ID, &a.Email, &a.Name, &a.MFA, &a.CreatedAt)
	return a, err
}

func updateMe(c *api.Ctx) (any, error) {
	var in struct {
		Name string `json:"name"`
	}
	if err := c.Decode(&in); err != nil {
		return nil, err
	}
	in.Name = strings.TrimSpace(in.Name)
	f := api.Fields{}
	checkName(f, in.Name)
	if err := f.Err(); err != nil {
		return nil, err
	}
	if _, err := c.Tx.Exec(c, `UPDATE accounts SET name = $2, updated_at = now() WHERE id = $1`, c.User.AccountID, in.Name); err != nil {
		return nil, err
	}
	return getMe(c)
}

func myTenants(c *api.Ctx) (any, error) {
	type tenant struct {
		ID     string `json:"id"`
		Slug   string `json:"slug"`
		Name   string `json:"name"`
		Active bool   `json:"active"`
	}
	rows, err := c.Tx.Query(c, `
		SELECT t.id::text, t.slug, t.name, t.active FROM members m JOIN tenants t ON t.id = m.tenant_id
		WHERE m.active ORDER BY t.name, t.id`)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[tenant])
	return map[string]any{"data": list}, err
}

func changeOwnPassword(c *api.Ctx) (any, error) {
	var in struct {
		Current string `json:"current_password"`
		New     string `json:"new_password"`
	}
	if err := c.Decode(&in); err != nil {
		return nil, err
	}
	f := api.Fields{}
	checkPassword(f, "new_password", in.New)
	if err := f.Err(); err != nil {
		return nil, err
	}
	release, err := acquireHashing(c)
	if err != nil {
		return nil, err
	}
	defer release()
	var hash string
	if err := c.Tx.QueryRow(c, `SELECT password_hash FROM account_passwords WHERE account_id = $1`, c.User.AccountID).Scan(&hash); err != nil {
		return nil, err
	}
	f.Check(verifyPassword(in.Current, hash), "current_password", "is wrong")
	if err := f.Err(); err != nil {
		return nil, err
	}
	return nil, setPassword(c, c.Tx, c.User.AccountID, in.New, c.User.SessionID)
}

// setPassword also ends every session except keepSession and voids open reset links. It lifts
// a lockout, except with two-factor login: whoever reads the email could then try codes forever.
func setPassword(ctx context.Context, tx pgx.Tx, accountID, password, keepSession string) error {
	hash, err := hashPassword(password)
	if err != nil {
		return err
	}
	b := &pgx.Batch{}
	b.Queue(`UPDATE accounts SET updated_at = now() WHERE id = $1`, accountID)
	b.Queue(`UPDATE account_passwords SET password_hash = $2 WHERE account_id = $1`, accountID, hash)
	b.Queue(`UPDATE account_passwords SET failed_logins = 0, locked_until = NULL
		WHERE account_id = $1 AND NOT EXISTS (SELECT 1 FROM account_mfa WHERE account_id = $1 AND confirmed)`, accountID)
	b.Queue(`DELETE FROM sessions WHERE account_id = $1 AND id::text <> $2`, accountID, keepSession)
	b.Queue(`DELETE FROM password_resets WHERE account_id = $1`, accountID)
	return tx.SendBatch(ctx, b).Close()
}

// forgotPassword always answers the same, whether or not the account exists.
func (m *module) forgotPassword(r *http.Request) (any, error) {
	var in struct {
		Email string `json:"email"`
	}
	if err := api.Decode(r, &in); err != nil {
		return nil, err
	}
	ctx, email := r.Context(), normalizeEmail(in.Email)
	var token string
	err := db.With(ctx, m.Pool, db.Email, email, func(tx pgx.Tx) error {
		var id string
		err := tx.QueryRow(ctx, `SELECT id::text FROM accounts WHERE email = $1 FOR UPDATE`, email).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := db.Enter(ctx, tx, db.Account, id); err != nil {
			return err
		}
		var justSent bool
		err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM password_resets WHERE created_at > now() - interval '1 minute')`).Scan(&justSent)
		if err != nil || justSent {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM password_resets`); err != nil { // only this account's, by RLS
			return err
		}
		var hash []byte
		token, hash, err = newToken(id)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO password_resets (account_id, token_hash, expires_at) VALUES ($1, $2, $3)`,
			id, hash, time.Now().Add(resetLife))
		return err
	})
	if err == nil && token != "" {
		api.Background(m.send(mailer.Message{To: email, Subject: "Reset your password",
			Body: "Open this link within one hour to choose a new password:\n\n" + m.AppURL + "/reset-password?token=" + token +
				"\n\nIf you did not ask for this, ignore this email."}))
	}
	return nil, err
}

func (m *module) resetPassword(r *http.Request) (any, error) {
	var in struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if err := api.Decode(r, &in); err != nil {
		return nil, err
	}
	f := api.Fields{}
	checkPassword(f, "password", in.Password)
	if err := f.Err(); err != nil {
		return nil, err
	}
	accountID, secret, ok := api.SplitToken(in.Token)
	if !ok {
		return nil, errBadToken
	}
	ctx := r.Context()
	release, err := acquireHashing(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	return nil, db.With(ctx, m.Pool, db.Account, accountID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM password_resets WHERE token_hash = $1 AND expires_at > now()`, hashSecret(secret))
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errBadToken
		}
		return setPassword(ctx, tx, accountID, in.Password, "")
	})
}

var errBadToken = &api.Error{Status: http.StatusBadRequest, Code: "invalid_token", Message: "the link is invalid, used or expired"}

// send returns a background job that delivers msg.
func (m *module) send(msg mailer.Message) func(context.Context) {
	return func(ctx context.Context) {
		if err := m.Mail(ctx, msg); err != nil {
			slog.Error("send mail", "subject", msg.Subject, "error", err)
		}
	}
}
