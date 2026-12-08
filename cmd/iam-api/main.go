package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"fintech-ledger-playground/internal/api"
	"fintech-ledger-playground/internal/config"
	"fintech-ledger-playground/internal/iam/access"
	"fintech-ledger-playground/internal/iam/admin"
	"fintech-ledger-playground/internal/iam/audit"
	"fintech-ledger-playground/internal/iam/catalog"
	"fintech-ledger-playground/internal/iam/guard"
	"fintech-ledger-playground/internal/iam/jobs"
	"fintech-ledger-playground/internal/iam/store"
	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/repository"
	"fintech-ledger-playground/internal/service"
	"fintech-ledger-playground/internal/session"
	"fintech-ledger-playground/internal/startup"
	"fintech-ledger-playground/internal/worker"
)

func main() {
	// Used as the container healthcheck: the runtime image has no shell or curl.
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(startup.Healthcheck("HTTP_ADDR", ":8080"))
	}

	cfg, err := config.Load()
	log := logger.New(os.Stdout, cfg.LogLevel, cfg.ServiceName)
	slog.SetDefault(log)
	if err != nil {
		log.Error("invalid configuration", "event", "app.lifecycle", "outcome", "failure", "reason", "config_invalid", "error", err)
		os.Exit(1)
	}

	// `iam-api bootstrap-superadmin --email <e> --by <you> --reason <why>`
	// (make superadmin): the first super admin (TRD §4.4). Replaced
	// grant-role. The password, for a new user, is typed at a prompt.
	if len(os.Args) > 1 && os.Args[1] == "bootstrap-superadmin" {
		if err := bootstrapSuperAdmin(cfg, log, os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "bootstrap-superadmin:", err)
			os.Exit(1)
		}
		return
	}

	// `iam-api sync-catalog [--check]`: sync internal/iam/catalog into
	// iam.access, or with --check print what a sync would change and exit 1
	// if anything would (for CI).
	if len(os.Args) > 1 && os.Args[1] == "sync-catalog" {
		if err := syncCatalogCmd(cfg, log, os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "sync-catalog:", err)
			os.Exit(1)
		}
		return
	}

	// `iam-api verify-audit [--from N]`: recompute iam.audit_log's hash chain
	// (spec/2026-12-05 TRD - IAM §7.3). Exit 1 on a break.
	if len(os.Args) > 1 && os.Args[1] == "verify-audit" {
		if err := verifyAudit(cfg, log, os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "verify-audit:", err)
			os.Exit(1)
		}
		return
	}

	if err := run(cfg, log); err != nil {
		log.Error("server exited with error", "error", err)
		os.Exit(1)
	}
}

func syncCatalogCmd(cfg config.Config, log *slog.Logger, args []string) error {
	fs := flag.NewFlagSet("sync-catalog", flag.ContinueOnError)
	check := fs.Bool("check", false, "print what a sync would change, change nothing, exit 1 if anything would")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db, err := startup.ConnectPostgres(ctx, log, cfg.DatabaseURL, 2)
	if err != nil {
		return err
	}
	defer db.Close()
	st := store.New(db, audit.NewWriter())
	if !*check {
		// A real sync refreshes the logged-in users' access sets, as at startup.
		rdb, err := connectRedis(ctx, log, cfg)
		if err != nil {
			return err
		}
		defer rdb.Close()
		return syncCatalog(ctx, log, st.WithRefresher(access.New(rdb)))
	}
	d, err := st.CatalogDiff(ctx, catalog.All())
	if err != nil {
		return err
	}
	if d.Empty() {
		fmt.Println("catalog in sync")
		return nil
	}
	for name, codes := range map[string][]string{"added": d.Added, "retired": d.Retired, "revived": d.Revived, "updated": d.Updated, "regranted": d.Regranted} {
		for _, c := range codes {
			fmt.Printf("%s: %s\n", name, c)
		}
	}
	return errors.New("catalog out of sync")
}

// syncCatalog makes iam.access match the code (TRD §6.3). iam-api runs it
// before serving and exits if it fails: a stale catalog would grant or
// refuse the wrong routes.
type catalogSyncer interface {
	SyncCatalog(ctx context.Context, entries []catalog.Entry) (store.SyncResult, error)
}

func syncCatalog(ctx context.Context, log *slog.Logger, st catalogSyncer) error {
	r, err := st.SyncCatalog(ctx, catalog.All())
	if errors.Is(err, store.ErrCacheStale) {
		// The sync committed; only added access is missing from some sessions
		// until their next login. Serve anyway.
		log.ErrorContext(ctx, "access catalog synced, access cache not refreshed", "event", "iam.catalog", "outcome", "partial",
			"reason", "cache_stale", "error", err,
			"added", len(r.Added), "retired", len(r.Retired), "revived", len(r.Revived), "updated", len(r.Updated), "regranted", len(r.Regranted))
		return nil
	}
	if err != nil {
		log.ErrorContext(ctx, "access catalog sync failed", "event", "iam.catalog", "outcome", "failure", "reason", "sync_failed", "error", err)
		return err
	}
	if !r.Empty() {
		log.InfoContext(ctx, "access catalog synced", "event", "iam.catalog", "outcome", "success",
			"added", len(r.Added), "retired", len(r.Retired), "revived", len(r.Revived), "updated", len(r.Updated), "regranted", len(r.Regranted))
	}
	return nil
}

// verifyAudit checks the audit chain after --from (0: all of it) and prints
// the last verified id. A break is an error naming the first bad row.
func verifyAudit(cfg config.Config, log *slog.Logger, args []string) error {
	fs := flag.NewFlagSet("verify-audit", flag.ContinueOnError)
	from := fs.Int64("from", 0, "verify the rows after this id (0: from the start)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	db, err := startup.ConnectPostgres(ctx, log, cfg.DatabaseURL, 2)
	if err != nil {
		return err
	}
	defer db.Close()
	last, err := audit.Verify(ctx, db, *from)
	if err != nil {
		return fmt.Errorf("%w (rows up to id %d are intact)", err, last)
	}
	fmt.Printf("audit chain intact through id %d\n", last)
	return nil
}

func connectRedis(ctx context.Context, log *slog.Logger, cfg config.Config) (*redis.Client, error) {
	rdb := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr, Username: cfg.RedisUsername, Password: cfg.RedisPassword, DB: cfg.RedisDB})
	if err := startup.Retry(ctx, log, "redis", func(ctx context.Context) error { return rdb.Ping(ctx).Err() }); err != nil {
		rdb.Close()
		return nil, fmt.Errorf("connect redis: %w", err)
	}
	return rdb, nil
}

func run(cfg config.Config, log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := startup.ConnectPostgres(ctx, log, cfg.DatabaseURL, 20)
	if err != nil {
		return err
	}
	defer db.Close()

	// Redis before the catalog sync: the sync refreshes logged-in users'
	// access sets.
	rdb, err := connectRedis(ctx, log, cfg)
	if err != nil {
		return err
	}
	defer rdb.Close()
	accessCache := access.New(rdb)
	iamStore := store.New(db, audit.NewWriter()).WithRefresher(accessCache)
	if err := syncCatalog(ctx, log, iamStore); err != nil {
		return err
	}

	users := repository.NewUserRepo(db)
	sessions := session.NewRedisStore(rdb)
	authSvc, err := service.NewAuthService(users, repository.NewTokenHistoryRepo(db), sessions, session.NewLockout(rdb), iamStore,
		access.NewLoginBuilder(accessCache, db), cfg.BcryptCost)
	if err != nil {
		return err
	}
	if cfg.LoginIPFailures > 0 {
		authSvc.SetIPLimiter(session.NewIPLimit(rdb, cfg.LoginIPFailures, cfg.LoginIPWindow))
	}

	adminSvc := admin.New(admin.PG(iamStore), accessCache, sessions)

	// The membership-expiry and audit-verify jobs (TRD §6.4, §7.3), one
	// leader per job across replicas. They stop, releasing their leases,
	// before the pool closes.
	jobsDone := make(chan struct{})
	go func() {
		defer close(jobsDone)
		worker.NewRunner(db, jobs.Jobs(adminSvc, jobs.NewVerifier(db))...).Run(ctx)
	}()
	defer func() { stop(); <-jobsDone }()

	gin.SetMode(gin.ReleaseMode)
	router, err := api.NewRouter(api.Deps{
		Logger: log,
		Auth:   authSvc,
		Users:  service.NewUserService(users),
		Guard:  guard.New(rdb),
		IAM: api.IAMDeps{
			Admin:    adminSvc,
			Reader:   iamStore,
			Sessions: sessions,
		},
		TrustedProxies: cfg.TrustedProxies,
		ConsoleToken:   cfg.ConsoleToken,
		Ready: func(ctx context.Context) error {
			return errors.Join(db.Ping(ctx), rdb.Ping(ctx).Err())
		},
	})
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
