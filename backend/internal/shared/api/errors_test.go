package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestToError(t *testing.T) {
	pg := func(code string) error { return fmt.Errorf("query: %w", &pgconn.PgError{Code: code}) }
	for _, c := range []struct {
		err    error
		status int // 0: internal
		code   string
	}{
		{pg("55P03"), 503, "busy"},
		{pg("57014"), 503, "busy"},
		{pg("40P01"), 503, "busy"},
		{pg("25P03"), 503, "busy"},
		{context.DeadlineExceeded, 503, "busy"},
		{fmt.Errorf("timeout: %w", fmt.Errorf("context already done: %w", context.DeadlineExceeded)), 503, "busy"},
		{context.Canceled, 0, ""},
		{pg("42601"), 0, ""},
		{errors.New("x"), 0, ""},
		{pg("23505"), 409, "duplicate"},
		{pg("23503"), 422, "invalid_reference"},
		{pg("P0001"), 422, "invalid"},
		{pg("23514"), 422, "invalid"},
		{pgx.ErrNoRows, 404, "not_found"},
		{fmt.Errorf("wrapped: %w", Forbidden("no")), 403, "forbidden"},
	} {
		got := toError(c.err)
		if got == nil {
			got = &Error{}
		}
		if got.Status != c.status || got.Code != c.code {
			t.Errorf("%v: want %d %q, got %d %q", c.err, c.status, c.code, got.Status, got.Code)
		}
	}
}

func TestRequestsHaveADeadline(t *testing.T) {
	r := NewRouter(nil, nil, nil)
	var left time.Duration
	r.Public("GET /x", func(req *http.Request) (any, error) {
		deadline, _ := req.Context().Deadline()
		left = time.Until(deadline)
		return nil, nil
	})
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/x", nil))
	if left <= 0 || left > requestTimeout {
		t.Fatalf("want at most %v left, got %v", requestTimeout, left)
	}
}
