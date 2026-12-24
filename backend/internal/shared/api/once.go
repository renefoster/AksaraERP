package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/jackc/pgx/v5"

	"erp/internal/shared/secret"
)

const maxBody = 1 << 20

// once runs the route, or returns the saved answer when the same member already sent
// this request with the same Idempotency-Key. The key is saved in the same transaction
// as the work, so a failed request leaves no key and can be sent again. Answers can hold
// private data, so they are encrypted and the request is only kept as a fingerprint.
func (c *Ctx) once(route Route) (any, error) {
	key := c.Request.Header.Get("Idempotency-Key")
	if key == "" {
		if route.NeedsKey {
			return nil, &Error{Status: http.StatusBadRequest, Code: "key_required", Message: "send an Idempotency-Key header"}
		}
		return route.Do(c)
	}
	if len(key) > 200 {
		return nil, BadRequest("the Idempotency-Key is longer than 200 characters")
	}
	body, err := io.ReadAll(http.MaxBytesReader(nil, c.Request.Body, maxBody))
	if err != nil {
		return nil, BadRequest("cannot read the body: " + err.Error())
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(body))
	request := fmt.Appendf(nil, "%s %s\n%s", c.Request.Method, c.Request.URL.RequestURI(), body)
	hash, err := secret.TaggedFingerprint(request)
	if err != nil {
		return nil, err
	}
	place := "idempotency_keys:" + c.User.TenantID + ":" + c.User.MemberID + ":" + key
	namespace := c.User.TenantID + ":" + c.User.MemberID + ":" + key

	// Serialize repeats of the same key. The first request holds this lock through
	// commit, so a concurrent caller reads the saved answer instead of a blank row.
	if _, err := c.Tx.Exec(c, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, namespace); err != nil {
		return nil, err
	}

	// Waits while another request with this key is still running.
	tag, err := c.Tx.Exec(c, `
		INSERT INTO idempotency_keys (tenant_id, member_id, key, request_hash) VALUES ($1, $2, $3, $4)
		ON CONFLICT DO NOTHING`, c.User.TenantID, c.User.MemberID, key, hash)
	if err != nil {
		return nil, err
	}
	const where = ` WHERE tenant_id = $1 AND member_id = $2 AND key = $3`
	if tag.RowsAffected() == 0 {
		var savedHash, saved []byte
		err := c.Tx.QueryRow(c, `SELECT request_hash, response FROM idempotency_keys`+where,
			c.User.TenantID, c.User.MemberID, key).Scan(&savedHash, &saved)
		if errors.Is(err, pgx.ErrNoRows) { // cleaned up in between
			return nil, Conflict("key_expired", "this Idempotency-Key has expired")
		}
		if err != nil {
			return nil, err
		}
		// The saved hash may have been made with an older key, see docs/KEY-ROTATION.md.
		same, err := secret.SameFingerprint(request, savedHash)
		if errors.Is(err, secret.ErrUnknownKey) {
			return nil, errKeyRetired
		}
		if err != nil {
			return nil, err
		}
		if !same {
			return nil, Conflict("key_reused", "this Idempotency-Key was used for a different request")
		}
		if saved == nil {
			return nil, nil
		}
		answer, err := secret.Open(saved, place)
		if errors.Is(err, secret.ErrUnknownKey) {
			return nil, errKeyRetired
		}
		return json.RawMessage(answer), err
	}
	out, err := route.Do(c)
	if err != nil {
		return nil, err
	}
	if out == nil {
		return nil, nil
	}
	answer, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	sealed, err := secret.Seal(answer, place)
	if err != nil {
		return nil, err
	}
	_, err = c.Tx.Exec(c, `UPDATE idempotency_keys SET response = $4`+where, c.User.TenantID, c.User.MemberID, key, sealed)
	return out, err
}

// The data key was replaced and the old one removed before this key expired.
var errKeyRetired = Conflict("key_expired", "this Idempotency-Key has expired")
