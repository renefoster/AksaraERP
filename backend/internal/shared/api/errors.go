package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Error is a failure the client may see. Any other error becomes a bare 500.
type Error struct {
	Status  int               `json:"-"`
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Fields  map[string]string `json:"fields,omitempty"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func BadRequest(msg string) error {
	return &Error{Status: http.StatusBadRequest, Code: "bad_request", Message: msg}
}
func Unauthorized(msg string) error {
	return &Error{Status: http.StatusUnauthorized, Code: "unauthorized", Message: msg}
}
func Forbidden(msg string) error {
	return &Error{Status: http.StatusForbidden, Code: "forbidden", Message: msg}
}
func NotFound() error {
	return &Error{Status: http.StatusNotFound, Code: "not_found", Message: "not found"}
}
func Conflict(code, msg string) error {
	return &Error{Status: http.StatusConflict, Code: code, Message: msg}
}

var errNeedsMFA = &Error{Status: http.StatusForbidden, Code: "mfa_required", Message: "private data needs two-factor login; switch it on in your account"}

// InvalidReference is the answer to a write that names a record that does not exist here.
func InvalidReference() error {
	return &Error{Status: http.StatusUnprocessableEntity, Code: "invalid_reference", Message: "a referenced record does not exist"}
}

// Fields collects validation messages per input field.
type Fields map[string]string

func (f Fields) Check(ok bool, field, msg string) {
	if _, seen := f[field]; !ok && !seen {
		f[field] = msg
	}
}

func (f Fields) Err() error {
	if len(f) == 0 {
		return nil
	}
	return &Error{Status: http.StatusUnprocessableEntity, Code: "invalid", Message: "validation failed", Fields: f}
}

// IsDBCode reports whether err is a PostgreSQL error with this SQLSTATE.
func IsDBCode(err error, code string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code
}

const codeBusy = "busy"

// toError maps any error to what the client sees; nil means an internal error.
func toError(err error) *Error {
	var e *Error
	switch {
	case errors.As(err, &e):
	case errors.Is(err, pgx.ErrNoRows):
		errors.As(NotFound(), &e)
	case IsDBCode(err, "23505"):
		errors.As(Conflict("duplicate", "a record with the same unique value already exists"), &e)
	case IsDBCode(err, "23P01"):
		errors.As(Conflict("overlap", "the dates overlap those of another record"), &e)
	case IsDBCode(err, "23503"):
		errors.As(InvalidReference(), &e)
	case IsDBCode(err, "P0001"): // RAISE EXCEPTION in our own triggers, written for the client
		var pgErr *pgconn.PgError
		errors.As(err, &pgErr)
		e = &Error{Status: http.StatusUnprocessableEntity, Code: "invalid", Message: pgErr.Message}
	case IsDBCode(err, "23514"), IsDBCode(err, "22P02"), IsDBCode(err, "22021"), IsDBCode(err, "22P05"):
		e = &Error{Status: http.StatusUnprocessableEntity, Code: "invalid", Message: "a value is not allowed"}
	case IsDBCode(err, "55P03"), IsDBCode(err, "57014"), IsDBCode(err, "40P01"), IsDBCode(err, "25P03"), // lock, statement, deadlock, idle
		errors.Is(err, context.DeadlineExceeded):
		e = &Error{Status: http.StatusServiceUnavailable, Code: codeBusy, Message: "the server is busy; try again in a moment"}
	}
	return e
}
