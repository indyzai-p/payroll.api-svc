// payroll-api-svc serves the payroll workspace API. Data lives in MySQL, PostgreSQL or Oracle behind indyzai.db-svc; callers
// are authenticated by the auth service. `payroll-api-svc healthcheck` probes the local server, and
// `payroll-api-svc worker` processes queued payroll disbursements and
// consumes staff events from AMQP_URL.
package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"indyzai/payroll/internal/platform/telemetry"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"indyzai/payroll/internal/events"
	"indyzai/payroll/internal/httpapi"
	"indyzai/payroll/internal/platform/accesslog"
	"indyzai/payroll/internal/platform/dbsvc"
	"indyzai/payroll/internal/workspace"
)

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func healthcheck(addr string) error {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	client := http.Client{Timeout: 5 * time.Second}
	res, err := client.Get("http://127.0.0.1:" + port + "/healthz")
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", res.StatusCode)
	}
	return nil
}

func run() error {
	name := "payroll-api"
	if len(os.Args) > 1 && os.Args[1] == "worker" {
		name = "payroll-worker"
	}
	defer telemetry.Start(name)()
	addr := env("HTTP_ADDR", ":8080")
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		return healthcheck(addr)
	}
	keys, err := workspace.NewKeyring(os.Getenv("PAYROLL_ENCRYPTION_KEYS"), os.Getenv("PAYROLL_ENCRYPTION_ACTIVE_KEY_ID"))
	if err != nil {
		return err
	}
	engine := workspace.Engine(env("PAYROLL_DB", "mysql"))
	if engine != workspace.MySQL && engine != workspace.Postgres && engine != workspace.Oracle {
		return errors.New("PAYROLL_DB must be mysql, postgres or oracle")
	}
	dbAddr, dbToken := os.Getenv("DBSVC_ADDR"), os.Getenv("DBSVC_TOKEN")
	if dbAddr == "" || dbToken == "" {
		return errors.New("set DBSVC_ADDR (the db-svc server of PAYROLL_DB) and DBSVC_TOKEN")
	}
	client, err := dbsvc.Dial(dbAddr, env("DBSVC_MODULE", "payroll"), dbToken)
	if err != nil {
		return errors.New("invalid DBSVC configuration (DBSVC_ADDR, DBSVC_TOKEN)")
	}
	db := client.DB()
	defer db.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := workspace.LoadDefaultRules(ctx, db); err != nil {
		return fmt.Errorf("load pay_rules (seeded by db-svc): %w", err)
	}
	go refreshRules(ctx, db)
	store := &workspace.SQLStore{DB: db, Keys: keys, Engine: engine}
	if len(os.Args) > 1 && os.Args[1] == "worker" {
		if name := os.Getenv("PAYROLL_TIMEZONE"); name != "" {
			if workspace.Location, err = time.LoadLocation(name); err != nil {
				return errors.New("unknown PAYROLL_TIMEZONE")
			}
		}
		if url := os.Getenv("AMQP_URL"); url != "" {
			go func() {
				if err := events.Run(ctx, store, url); err != nil {
					slog.Error("event consumer stopped", "error", err)
					stop()
				}
			}()
		}
		return work(ctx, store)
	}
	auth, err := httpapi.NewAuth(env("AUTH_GRPC_ADDR", "auth-api:30051"))
	if err != nil {
		return err
	}
	directory, err := httpapi.NewDirectory(env("AUTH_GRPC_ADDR", "auth-api:30051"))
	if err != nil {
		return err
	}
	var origins []string
	for _, o := range strings.Split(os.Getenv("CORS_ORIGINS"), ",") {
		if o = strings.TrimSpace(o); o != "" {
			origins = append(origins, o)
		}
	}
	api := &httpapi.Server{
		Auth:      auth,
		Store:     store,
		Async:     os.Getenv("PAYROLL_ASYNC") == "true",
		Roles:     httpapi.Roles(os.Getenv("PAYROLL_WORKSPACE_ROLES")),
		Directory: directory,
		POS:       httpapi.NewPOS(env("AUTH_HTTP_URL", "http://auth-api:3504"), env("POS_API_URL", "http://pos-api:8080")),
		Origins:   origins,
		Ping: func(ctx context.Context) error {
			// A query, not a ping: it also shows that the schema is installed and the credential accepted.
			rows, err := db.QueryContext(ctx, engine.Bind("SELECT tenant_id FROM pay_workspace WHERE tenant_id = ?"), "-")
			if err != nil {
				return err
			}
			return rows.Close()
		},
	}
	server := &http.Server{
		Addr: addr, Handler: accesslog.Handler(accesslog.New(telemetry.Tee(os.Stdout)), telemetry.HTTP(api.Handler(), accesslog.Route)),
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: time.Minute,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		server.Shutdown(shutdown) //nolint:errcheck // exiting anyway
	}()
	slog.Info("payroll-api-svc listening", "addr", addr)
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// refreshRules picks up changes to the default rules without a restart.
func refreshRules(ctx context.Context, db *sql.DB) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
			if err := workspace.LoadDefaultRules(ctx, db); err != nil {
				slog.Warn("keeping the previous default rules", "error", err)
			}
		}
	}
}

func work(ctx context.Context, store workspace.Queue) error {
	slog.Info("payroll worker started")
	seen := map[string]int64{}
	for {
		if err := workspace.ProcessQueued(ctx, store, seen); err != nil {
			slog.Error("payroll worker", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(3 * time.Second):
		}
	}
}

func main() {
	if err := run(); err != nil {
		slog.Error("payroll-api-svc", "error", err)
		os.Exit(1)
	}
}
