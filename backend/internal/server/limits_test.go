package server_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"erp/internal/db"
	"erp/internal/server"
)

// useAPIPool runs the test's requests on a pool of its own; settings go into the url.
func useAPIPool(t *testing.T, settings string) *pgxpool.Pool {
	t.Helper()
	pool, err := db.NewAPIPool(t.Context(), app.Config().ConnString()+"?"+settings)
	if err != nil {
		t.Fatal(err)
	}
	cfg, shared := config(1<<30), router
	cfg.Pool = pool
	router = server.New(cfg)
	t.Cleanup(func() { router = shared; pool.Close() })
	return pool
}

// lockCompany locks the company row from the owner connection until release or the test's end.
// Adding a branch waits for it.
func lockCompany(t *testing.T, tn tenant) (release func()) {
	t.Helper()
	ctx := context.Background()
	tx, err := owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release = func() { tx.Rollback(ctx) }
	t.Cleanup(release)
	if err := db.Enter(ctx, tx, db.Tenant, tn.id); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := tx.QueryRow(ctx, `SELECT id::text FROM companies WHERE id = $1 FOR UPDATE`, tn.company).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return release
}

func wantBusy(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	var out struct{ Error struct{ Code string } }
	json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != 503 || out.Error.Code != "busy" || w.Header().Get("Retry-After") != "5" {
		t.Fatalf("want 503 busy with Retry-After, got %d %v %s", w.Code, w.Header(), w.Body)
	}
}

// getMe has its own time limit, so a broken limit fails the test instead of hanging it.
func getMe(t *testing.T, c client, limit time.Duration) *httptest.ResponseRecorder {
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, "GET", "/v1/me", nil)
	req.Header.Set("Authorization", "Bearer "+c.token)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func TestAPIPoolHasLimits(t *testing.T) {
	custom := useAPIPool(t, "lock_timeout=1s&options=-c%20statement_timeout%3D2s")
	for name, want := range map[string][3]string{ // api, owner, set in the url
		"lock_timeout":                        {"5s", "0", "1s"},
		"statement_timeout":                   {"30s", "0", "2s"},
		"idle_in_transaction_session_timeout": {"1min", "0", "1min"},
	} {
		for i, pool := range []*pgxpool.Pool{app, owner, custom} {
			var got string
			if err := pool.QueryRow(t.Context(), "SHOW "+name).Scan(&got); err != nil || got != want[i] {
				t.Errorf("%s of pool %d: want %s, got %s %v", name, i, want[i], got, err)
			}
		}
	}
}

// Uses the real lock_timeout, so it takes five seconds.
func TestBlockedWriteIsBusyAndCanBeSentAgain(t *testing.T) {
	tn := newTenant(t)
	release := lockCompany(t, tn)
	path, body := "/v1/companies/"+tn.company+"/branches", obj{"code": "B1", "name": "One"}
	start := time.Now()
	wantBusy(t, tn.send("POST", path, key("busy"), body))
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("lock_timeout did not end the wait: %v", took)
	}
	release()
	if out := tn.call(200, "GET", path, nil); out["total"] != 0.0 {
		t.Fatalf("a refused write was saved: %v", out)
	}
	first := tn.callWith(key("busy"), 201, "POST", path, body)
	again := tn.callWith(key("busy"), 201, "POST", path, body)
	if first["id"] == nil || first["id"] != again["id"] {
		t.Fatalf("want the same answer twice, got %v and %v", first, again)
	}
	if out := tn.call(200, "GET", path, nil); out["total"] != 1.0 {
		t.Fatalf("want one branch, got %v", out)
	}
}

func TestBlockedRequestsFreeTheirConnections(t *testing.T) {
	tn := newTenant(t)
	useAPIPool(t, "pool_max_conns=2&lock_timeout=500ms")
	lockCompany(t, tn)
	answers := make(chan *httptest.ResponseRecorder, 2)
	for _, code := range []string{"B1", "B2"} {
		go func() {
			answers <- tn.send("POST", "/v1/companies/"+tn.company+"/branches", nil, obj{"code": code, "name": code})
		}()
	}
	waitForLocks(t, 2)
	if w := getMe(t, tn.client, 10*time.Second); w.Code != 200 {
		t.Errorf("an unrelated request failed: %d %s", w.Code, w.Body)
	}
	for range 2 {
		wantBusy(t, <-answers)
	}
}

// waitForLocks returns once n requests wait for a locked row, or the holder of the queue for it.
func waitForLocks(t *testing.T, n int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		var waiting int
		err := owner.QueryRow(t.Context(), `SELECT count(*) FROM pg_locks WHERE NOT granted AND locktype IN ('transactionid', 'tuple')`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting >= n {
			return
		}
	}
	t.Fatalf("fewer than %d requests wait for a lock", n)
}

func TestWaitingForAConnectionIsBusy(t *testing.T) {
	tn := newTenant(t)
	pool := useAPIPool(t, "pool_max_conns=1")
	err := pgx.BeginFunc(t.Context(), pool, func(pgx.Tx) error { // holds the only connection
		wantBusy(t, getMe(t, tn.client, 100*time.Millisecond))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if w := getMe(t, tn.client, 10*time.Second); w.Code != 200 {
		t.Fatalf("the pool did not recover: %d %s", w.Code, w.Body)
	}
}
