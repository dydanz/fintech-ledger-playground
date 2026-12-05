// Command ledger-console serves the web console (spec/2026-11-10 Web
// Console Design): the built React app and its /console/api routes.
package main

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"fintech-ledger-playground/internal/config"
	"fintech-ledger-playground/internal/console"
	"fintech-ledger-playground/internal/iam/guard"
	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/startup"
)

func main() {
	// Used as the container healthcheck: the runtime image has no shell or curl.
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(startup.Healthcheck("CONSOLE_HTTP_ADDR", ":8090"))
	}

	cfg, err := config.LoadConsole()
	log := logger.New(os.Stdout, cfg.LogLevel, cfg.ServiceName)
	slog.SetDefault(log)
	if err != nil {
		log.Error("invalid configuration", "event", "app.lifecycle", "outcome", "failure", "reason", "config_invalid", "error", err)
		os.Exit(1)
	}
	if err := run(cfg, log); err != nil {
		log.Error("server exited with error", "event", "app.lifecycle", "outcome", "failure", "reason", "startup_failed", "error", err)
		os.Exit(1)
	}
}

func run(cfg config.ConsoleConfig, log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	web := os.DirFS(cfg.WebDir)
	if _, err := fs.Stat(web, "index.html"); err != nil {
		return fmt.Errorf("CONSOLE_WEB_DIR %s has no built app: %w", cfg.WebDir, err)
	}

	// Redis holds iam-api's sessions and access sets: the guard checks the
	// console's own API routes against it. Startup waits for it; readiness
	// doesn't include it, as for ledger-api: an outage fails those routes
	// (503) and still serves the app.
	rdb := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr, Username: cfg.RedisUsername, Password: cfg.RedisPassword, DB: cfg.RedisDB})
	defer rdb.Close()
	if err := startup.Retry(ctx, log, "redis", func(ctx context.Context) error { return rdb.Ping(ctx).Err() }); err != nil {
		return fmt.Errorf("connect redis: %w", err)
	}

	var loki *console.Loki
	if cfg.LokiURL != "" {
		loki = console.NewLoki(cfg.LokiURL, 5*time.Second)
	}
	gin.SetMode(gin.ReleaseMode)
	router, err := console.NewRouter(console.Deps{Logger: log, Web: web, TrustedProxies: cfg.TrustedProxies, AllowedHosts: cfg.AllowedHosts,
		Auth:   console.Upstream{Name: "iam-api", BaseURL: cfg.AuthAPIURL, ConsoleToken: cfg.ProxyToken},
		Ledger: console.Upstream{Name: "ledger-api", BaseURL: cfg.LedgerAPIURL},
		Demo:   console.DemoConfig{Enabled: cfg.DemoActions, OnboardingToken: cfg.OnboardingToken, PaymentsToken: cfg.PaymentsToken},
		Ops:    console.OpsConfig{ReadToken: cfg.ReadToken, Loki: loki, GrafanaURL: cfg.GrafanaURL},
		Guard:  guard.New(rdb)})
	if err != nil {
		return err
	}
	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           router,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	return startup.Serve(ctx, log, srv, cfg.ShutdownTimeout)
}
