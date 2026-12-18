package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"erp/internal/db"
)

// Event is how modules work together without knowing each other. The module that owns
// it declares a variable and publishes; other modules listen with InTx or Later.
// Listeners of a plugin run only in companies that have the plugin switched on. They
// act for the module, so the caller's permissions are not checked again.
type Event[T any] struct{ Name string }

type listener struct {
	plugin string
	run    func(c *Ctx, payload any) error
}

// InTx runs fn inside the publisher's transaction: if fn fails, everything is undone.
// For postings that must never be half done. Listeners run in catalogue order.
func (e Event[T]) InTx(r *Router, fn func(*Ctx, T) error) {
	r.inTx[e.Name] = append(r.inTx[e.Name], listener{r.plugin, func(c *Ctx, v any) error { return fn(c, v.(T)) }})
}

// Later runs fn in the worker after the publisher has committed, and again until it
// succeeds. Its database changes happen exactly once, but anything outside the database
// (email, another API) can happen twice. Events may arrive in a different order, and the
// payload is stored as JSON, so it should hold ids, never private data.
func (e Event[T]) Later(r *Router, fn func(*Ctx, T) error) {
	if slices.ContainsFunc(r.later[e.Name], func(l listener) bool { return l.plugin == r.plugin }) {
		panic(e.Name + ": " + r.plugin + " already listens")
	}
	r.later[e.Name] = append(r.later[e.Name], listener{r.plugin, func(c *Ctx, v any) error {
		var payload T
		if err := json.Unmarshal(v.([]byte), &payload); err != nil {
			return err
		}
		return fn(c, payload)
	}})
}

// Daily arrives once a day, after midnight in Jakarta, for every active company. Listen
// with Later. The payload is the day as YYYY-MM-DD. Do everything that is due up to that
// day, because a day is skipped when no server was running.
// shortcut: one time zone for all companies, add one per company when they work abroad.
var Daily = Event[string]{Name: "core.daily"}

var jakarta = time.FixedZone("WIB", 7*60*60)

// QueueDaily queues the Daily event of a day, once, however often it is called.
func (r *Router) QueueDaily(ctx context.Context, day string) error {
	return db.With(ctx, r.pool, db.Worker, "on", func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO daily_runs (day) VALUES ($1::date) ON CONFLICT DO NOTHING`, day)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		// The new day covers older ones, so they do not pile up for a suspended tenant.
		if _, err := tx.Exec(ctx, `DELETE FROM event_queue WHERE event = $1`, Daily.Name); err != nil {
			return err
		}
		for _, l := range r.later[Daily.Name] {
			_, err := tx.Exec(ctx, `
				INSERT INTO event_queue (tenant_id, company_id, event, plugin, payload)
				SELECT c.tenant_id, c.id, $1, $2, to_json($3::text) FROM companies c
				WHERE c.active AND ($2 = '' OR EXISTS (SELECT 1 FROM company_plugins p WHERE p.company_id = c.id AND p.plugin = $2))`,
				Daily.Name, l.plugin, day)
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// Publish runs the InTx listeners and queues the Later ones, all in the current transaction.
func (e Event[T]) Publish(c *Ctx, payload T) error { return c.publish(e.Name, payload) }

func (c *Ctx) publish(event string, payload any) error {
	inTx, later := c.router.inTx[event], c.router.later[event]
	if len(inTx)+len(later) == 0 {
		return nil
	}
	if c.CompanyID == "" {
		return errors.New(event + ": events belong to a company")
	}
	if c.depth == 10 {
		return errors.New(event + ": listeners keep publishing events to each other")
	}
	c.depth++
	defer func() { c.depth-- }()

	rows, err := c.Tx.Query(c, `SELECT plugin FROM company_plugins WHERE company_id = $1`, c.CompanyID)
	if err != nil {
		return err
	}
	enabled, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	on := func(l listener) bool { return l.plugin == "" || slices.Contains(enabled, l.plugin) }
	for _, l := range inTx {
		if on(l) {
			if err := l.run(c, payload); err != nil {
				return err
			}
		}
	}
	for _, l := range later {
		if !on(l) {
			continue
		}
		body, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		_, err = c.Tx.Exec(c, `INSERT INTO event_queue (tenant_id, company_id, event, plugin, payload) VALUES ($1, $2, $3, $4, $5::json)`,
			c.User.TenantID, c.CompanyID, event, l.plugin, string(body))
		if err != nil {
			return err
		}
	}
	return nil
}

const (
	deliveryTimeout = 30 * time.Second // must stay under the first retry, one minute
	keyLife         = "7 days"
)

// Work delivers queued events until ctx ends. Several processes can run it at once.
func (r *Router) Work(ctx context.Context) {
	var cleaned time.Time
	var queued string
	for ctx.Err() == nil {
		if day := time.Now().In(jakarta).Format(time.DateOnly); day != queued {
			if err := r.QueueDaily(ctx, day); err == nil {
				queued = day
			} else if ctx.Err() == nil {
				slog.Error("queue the daily events", "error", err)
			}
		}
		if time.Since(cleaned) > time.Hour {
			cleaned = time.Now()
			err := db.With(ctx, r.pool, db.Worker, "on", func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `DELETE FROM idempotency_keys WHERE created_at < now() - interval '`+keyLife+`'`)
				return err
			})
			if err != nil {
				slog.Error("delete old idempotency keys", "error", err)
			}
		}
		found, err := r.Deliver(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Error("read the event queue", "error", err)
		}
		if !found {
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
	}
}

// Deliver handles one due event and reports whether there was one.
func (r *Router) Deliver(ctx context.Context) (found bool, err error) {
	var id int64
	var tenantID, companyID, event, plugin string
	// Plan the retry first, in its own transaction, so even a crash only delays the event.
	err = db.With(ctx, r.pool, db.Worker, "on", func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			UPDATE event_queue SET attempts = attempts + 1,
			       run_at = now() + least(power(2, least(attempts, 6)), 60) * interval '1 minute'
			WHERE id = (SELECT id FROM event_queue WHERE run_at <= now() ORDER BY run_at, id LIMIT 1 FOR UPDATE SKIP LOCKED)
			RETURNING id, tenant_id::text, company_id::text, event, plugin`).Scan(&id, &tenantID, &companyID, &event, &plugin)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	run, cancel := context.WithTimeout(ctx, deliveryTimeout)
	defer cancel()
	c := &Ctx{Context: run, User: &Principal{Actor: BySystem, TenantID: tenantID}, CompanyID: companyID, router: r.registry}
	err = db.With(run, r.pool, db.Tenant, tenantID, func(tx pgx.Tx) error {
		c.Tx = tx
		return c.deliver(id, event, plugin)
	})
	if err == nil {
		c.committed()
		return true, nil
	}
	slog.Error("event failed, will retry", "id", id, "event", event, "plugin", plugin, "error", err)
	save, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelSave()
	if err := db.With(save, r.pool, db.Tenant, tenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(save, `UPDATE event_queue SET last_error = $2 WHERE id = $1`, id, err.Error())
		return err
	}); err != nil {
		slog.Error("save event error", "id", id, "error", err)
	}
	return true, nil
}

func (c *Ctx) deliver(id int64, event, plugin string) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p) // one bad listener must not stop the server
		}
	}()
	var payload []byte
	err = c.Tx.QueryRow(c, `SELECT payload::text FROM event_queue WHERE id = $1 FOR UPDATE`, id).Scan(&payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // another worker finished it
	}
	if err != nil {
		return err
	}
	var on bool
	err = c.Tx.QueryRow(c, `
		SELECT t.active AND ($2 = '' OR EXISTS (SELECT 1 FROM company_plugins WHERE company_id = $1 AND plugin = $2))
		FROM tenants t WHERE t.id = $3`, c.CompanyID, plugin, c.User.TenantID).Scan(&on)
	if err != nil {
		return err
	}
	if !on {
		return nil // stays in the queue until the tenant or the plugin is back
	}
	i := slices.IndexFunc(c.router.later[event], func(l listener) bool { return l.plugin == plugin })
	if i < 0 {
		return errors.New("no listener in this version")
	}
	if err := db.EnterCompany(c, c.Tx, c.CompanyID); err != nil {
		return err
	}
	if err := c.router.later[event][i].run(c, payload); err != nil {
		return err
	}
	_, err = c.Tx.Exec(c, `DELETE FROM event_queue WHERE id = $1`, id)
	return err
}
