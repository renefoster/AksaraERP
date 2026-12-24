// Command erp runs the API, applies migrations and holds the platform operator's commands.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"erp/internal/db"
	"erp/internal/platform"
	"erp/internal/server"
	"erp/internal/shared/mail"
	"erp/internal/shared/secret"
)

const usage = `usage: erp <command>
  serve            run the API and the event worker
  migrate          apply database migrations
  create-tenant    -slug s -name n -owner-email e -owner-name n
  suspend-tenant   -slug s
  resume-tenant    -slug s
  grant-plugin     -slug s -plugin key
  revoke-plugin    -slug s -plugin key
  reset-mfa        -email e   (lost phone: two-factor login off, all sessions ended)`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	if args[0] == "serve" {
		return serve(ctx)
	}

	var in platform.NewTenant
	var plugin, email string
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.StringVar(&in.Slug, "slug", "", "short name of the tenant, e.g. acme")
	flags.StringVar(&in.Name, "name", "", "tenant name")
	flags.StringVar(&in.OwnerEmail, "owner-email", "", "email of the first owner")
	flags.StringVar(&in.OwnerName, "owner-name", "", "name of the first owner")
	flags.StringVar(&plugin, "plugin", "", "plugin key")
	flags.StringVar(&email, "email", "", "email of an account")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	pool, err := connect(ctx, "MIGRATE_DATABASE_URL", pgxpool.New)
	if err != nil {
		return err
	}
	defer pool.Close()

	switch args[0] {
	case "migrate":
		return db.Migrate(ctx, pool)
	case "create-tenant":
		id, password, err := platform.Provision(ctx, pool, server.Plugins, in)
		if err != nil {
			return err
		}
		if password == "" {
			password = "unchanged, this account already exists"
		}
		fmt.Printf("tenant:   %s (%s)\nlogin:    %s\npassword: %s\n", in.Slug, id, in.OwnerEmail, password)
		return nil
	case "suspend-tenant":
		return platform.SetTenantActive(ctx, pool, in.Slug, false)
	case "resume-tenant":
		return platform.SetTenantActive(ctx, pool, in.Slug, true)
	case "grant-plugin":
		return platform.GrantPlugin(ctx, pool, server.Plugins, in.Slug, plugin)
	case "revoke-plugin":
		return platform.RevokePlugin(ctx, pool, server.Plugins, in.Slug, plugin)
	case "reset-mfa":
		return platform.ResetMFA(ctx, pool, email)
	}
	return errors.New(usage)
}

func connect(ctx context.Context, env string, open func(context.Context, string) (*pgxpool.Pool, error)) (*pgxpool.Pool, error) {
	url := os.Getenv(env)
	if url == "" {
		return nil, fmt.Errorf("%s is not set", env)
	}
	return open(ctx, url)
}

func serve(ctx context.Context) error {
	if err := secret.SetKey(os.Getenv("DATA_KEY")); err != nil {
		return fmt.Errorf("DATA_KEY: %w", err)
	}
	pool, err := connect(ctx, "DATABASE_URL", db.NewAPIPool)
	if err != nil {
		return err
	}
	defer pool.Close()
	sender, err := mail.FromEnv()
	if err != nil {
		return err
	}
	appURL := os.Getenv("APP_URL")
	if appURL == "" {
		return errors.New("APP_URL is not set")
	}
	addr := os.Getenv("ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	router := server.New(platform.Config{Pool: pool, Plugins: server.Plugins, Mail: sender, AppURL: appURL,
		LoginsPerMin: 20, SitePerMin: 300, ClientIPHeader: os.Getenv("CLIENT_IP_HEADER")})
	ctx, stopWorker := context.WithCancel(ctx)
	worked := make(chan struct{})
	go func() {
		defer close(worked)
		router.Work(ctx)
	}()
	defer func() { // before the pool closes
		stopWorker()
		<-worked
	}()
	srv := &http.Server{
		Addr: addr, Handler: router,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 2 * time.Minute,
	}
	drained := make(chan error, 1)
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		drained <- srv.Shutdown(shutdown)
	}()
	log.Printf("listening on %s", addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return <-drained // let running requests finish before the pool closes
}
