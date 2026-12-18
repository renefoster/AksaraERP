// Package dbtest gives tests a freshly migrated erp_test database.
package dbtest

import (
	"context"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"

	"erp/internal/db"
)

// Open wipes erp_test and returns the owner and API connections. Test packages run
// in parallel but share the database, so each holds a lock until its process ends.
func Open() (owner, app *pgxpool.Pool) {
	ctx := context.Background()
	host := os.Getenv("TEST_DB_HOST")
	if host == "" {
		host = "127.0.0.1:5435"
	}
	owner = connect(ctx, "postgres://erp_owner:dev@"+host+"/erp_test")
	app = connect(ctx, "postgres://erp_app:dev@"+host+"/erp_test")
	lock, err := owner.Acquire(ctx) // never released
	must(err)
	_, err = lock.Exec(ctx, `SELECT pg_advisory_lock(1)`)
	must(err)
	_, err = owner.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`)
	must(err)
	must(db.Migrate(ctx, owner))
	return owner, app
}

func connect(ctx context.Context, url string) *pgxpool.Pool {
	pool, err := pgxpool.New(ctx, url)
	must(err)
	return pool
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}
