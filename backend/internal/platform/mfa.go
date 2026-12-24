package platform

import (
	"context"
	"crypto/hmac"

	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"erp/internal/shared/api"
	"erp/internal/shared/secret"
)

// Two-factor login with the codes of an authenticator app (TOTP, RFC 6238): six digits,
// SHA-1, a new code every 30 seconds. These are the settings every app supports.
const codeSeconds = 30

func codeAt(key []byte, step int64) string {
	h := hmac.New(sha1.New, key)
	binary.Write(h, binary.BigEndian, step)
	sum := h.Sum(nil)
	at := sum[len(sum)-1] & 0x0f
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(sum[at:])&0x7fffffff%1_000_000)
}

// matchCode returns the time step of a valid code. It allows one step of clock difference,
// and only steps after last, so a code works once.
func matchCode(key []byte, code string, now time.Time, last int64) (step int64, ok bool) {
	code = strings.ReplaceAll(code, " ", "")
	current := now.Unix() / codeSeconds
	for step := max(current-1, last+1); step <= current+1; step++ {
		if subtle.ConstantTimeCompare([]byte(codeAt(key, step)), []byte(code)) == 1 {
			return step, true
		}
	}
	return 0, false
}

var (
	// One answer for every failure, so nobody can probe for accounts or lockouts.
	errWrongLogin = &api.Error{Status: http.StatusUnauthorized, Code: "unauthorized",
		Message: "wrong email, password or code, or too many attempts; try again later"}
	errCodeNeeded = &api.Error{Status: http.StatusUnauthorized, Code: "mfa_required",
		Message: "also send the code from your authenticator app"}
	// For someone who is logged in. Not 401: the session itself is still good.
	errWrongAgain = &api.Error{Status: http.StatusForbidden, Code: "wrong_credentials",
		Message: "wrong password or code, or too many attempts; try again later"}
)

// checkLogin verifies the password and, with two-factor login on, the code. tx must be in
// the account's own context. Failures count towards the lockout: commit tx even when this
// returns an *api.Error.
func checkLogin(ctx context.Context, tx pgx.Tx, accountID, password, code string) (mfa bool, err error) {
	var hash string
	var locked bool
	err = tx.QueryRow(ctx, `SELECT password_hash, coalesce(locked_until > now(), false) FROM account_passwords WHERE account_id = $1 FOR UPDATE`,
		accountID).Scan(&hash, &locked)
	if err != nil {
		return false, err
	}
	correct := verifyPassword(password, hash)
	if locked {
		return false, errWrongLogin
	}
	if correct {
		key, confirmed, last, err := mfaOf(ctx, tx, accountID)
		if err != nil {
			return false, err
		}
		if mfa = confirmed; mfa {
			if code == "" {
				return false, errCodeNeeded
			}
			var step int64
			if step, correct = matchCode(key, code, time.Now(), last); correct {
				if _, err := tx.Exec(ctx, `UPDATE account_mfa SET last_step = $2 WHERE account_id = $1`, accountID, step); err != nil {
					return false, err
				}
			}
		}
	}
	if !correct {
		if err := countFailure(ctx, tx, accountID); err != nil {
			return false, err
		}
		return false, errWrongLogin
	}
	_, err = tx.Exec(ctx, `UPDATE account_passwords SET failed_logins = 0, locked_until = NULL WHERE account_id = $1`, accountID)
	return mfa, err
}

func countFailure(ctx context.Context, tx pgx.Tx, accountID string) error {
	_, err := tx.Exec(ctx, `
		UPDATE account_passwords SET
			failed_logins = CASE WHEN failed_logins + 1 >= $2 THEN 0 ELSE failed_logins + 1 END,
			locked_until  = CASE WHEN failed_logins + 1 >= $2 THEN now() + make_interval(mins => $3) END
		WHERE account_id = $1`, accountID, maxLoginFails, lockoutMinutes)
	return err
}

// mfaOf returns a nil key when the account has no authenticator. It locks the account, so
// logging in and switching two-factor login on or off happen one after the other.
func mfaOf(ctx context.Context, tx pgx.Tx, accountID string) (key []byte, confirmed bool, last int64, err error) {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM accounts WHERE id = $1 FOR UPDATE`, accountID); err != nil {
		return nil, false, 0, err
	}
	var sealed []byte
	err = tx.QueryRow(ctx, `SELECT secret, confirmed, last_step FROM account_mfa WHERE account_id = $1`, accountID).
		Scan(&sealed, &confirmed, &last)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, 0, nil
	}
	if err != nil {
		return nil, false, 0, err
	}
	key, err = secret.Open(sealed, "account_mfa:"+accountID)
	return key, confirmed, last, err
}

// checkAgain asks a logged-in person for their password and code again. Wrong guesses count
// as failed logins, so a stolen session cannot be used to try codes.
func checkAgain(c *api.Ctx, password, code string) error {
	release, err := acquireHashing(c)
	if err != nil {
		return err
	}
	defer release()
	_, err = checkLogin(c, c.Tx, c.User.AccountID, password, code)
	if errors.Is(err, errWrongLogin) || errors.Is(err, errCodeNeeded) {
		return c.KeepChanges(errWrongAgain)
	}
	return err
}

// startMFA makes a new secret for the authenticator app. Nothing changes at login until it is confirmed.
func startMFA(c *api.Ctx) (any, error) {
	var in struct {
		Password string `json:"password"`
	}
	if err := c.Decode(&in); err != nil {
		return nil, err
	}
	_, confirmed, _, err := mfaOf(c, c.Tx, c.User.AccountID)
	if err != nil {
		return nil, err
	}
	if confirmed {
		return nil, api.Conflict("mfa_enabled", "two-factor login is already on; switch it off first")
	}
	if err := checkAgain(c, in.Password, ""); err != nil {
		return nil, err
	}
	key := make([]byte, sha1.Size)
	if err := readRandom(key); err != nil {
		return nil, fmt.Errorf("generate MFA secret: %w", err)
	}
	sealed, err := secret.Seal(key, "account_mfa:"+c.User.AccountID)
	if err != nil {
		return nil, err
	}
	var email string
	err = c.Tx.QueryRow(c, `
		WITH saved AS (INSERT INTO account_mfa (account_id, secret) VALUES ($1, $2)
			ON CONFLICT (account_id) DO UPDATE SET secret = excluded.secret, created_at = now())
		SELECT email FROM accounts WHERE id = $1`, c.User.AccountID, sealed).Scan(&email)
	if err != nil {
		return nil, err
	}
	text := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(key)
	return map[string]string{"secret": text,
		"url": "otpauth://totp/AksaraERP:" + url.PathEscape(email) + "?secret=" + text + "&issuer=AksaraERP"}, nil
}

// confirmMFA switches two-factor login on once the app shows the right code. It ends the
// other sessions, which were made without a code.
func confirmMFA(c *api.Ctx) (any, error) {
	var in struct {
		Code string `json:"code"`
	}
	if err := c.Decode(&in); err != nil {
		return nil, err
	}
	key, confirmed, last, err := mfaOf(c, c.Tx, c.User.AccountID)
	if err != nil {
		return nil, err
	}
	if key == nil || confirmed {
		return nil, api.Conflict("mfa_not_started", "start two-factor login first")
	}
	var locked bool
	err = c.Tx.QueryRow(c, `SELECT coalesce(locked_until > now(), false) FROM account_passwords WHERE account_id = $1`, c.User.AccountID).Scan(&locked)
	if err != nil {
		return nil, err
	}
	if locked {
		return nil, errWrongAgain
	}
	step, ok := matchCode(key, in.Code, time.Now(), last)
	if !ok { // counts too: a stolen session must not guess its way to a second factor
		if err := countFailure(c, c.Tx, c.User.AccountID); err != nil {
			return nil, err
		}
		return nil, c.KeepChanges(errWrongAgain)
	}
	b := &pgx.Batch{}
	b.Queue(`UPDATE account_mfa SET confirmed = true, last_step = $2 WHERE account_id = $1`, c.User.AccountID, step)
	b.Queue(`DELETE FROM sessions WHERE account_id = $1 AND id <> $2`, c.User.AccountID, c.User.SessionID)
	b.Queue(`UPDATE sessions SET mfa = true WHERE id = $1`, c.User.SessionID)
	return nil, c.Tx.SendBatch(c, b).Close()
}

func disableMFA(c *api.Ctx) (any, error) {
	var in struct {
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if err := c.Decode(&in); err != nil {
		return nil, err
	}
	if err := checkAgain(c, in.Password, in.Code); err != nil {
		return nil, err
	}
	b := &pgx.Batch{}
	b.Queue(`DELETE FROM account_mfa WHERE account_id = $1`, c.User.AccountID)
	b.Queue(`UPDATE sessions SET mfa = false WHERE account_id = $1`, c.User.AccountID)
	return nil, c.Tx.SendBatch(c, b).Close()
}
