// Command payout-adapter is the core's outbound port for money-out
// (spec/money-out TRD §2.1, H1): POST /internal/v1/payouts debits the
// account into payout_clearing through ledger-api and, once the debit is
// SETTLED, writes one do_transfer command to its outbox in the same
// transaction; a leader job relays it to money-out.commands.v1, and another
// retries debits that weren't decided. It runs on the core database (schema
// payout, migrations/payout) and changes no core code. It consumes MOM's
// results from money-out.results.v1 (M5.2): SUCCEEDED finalizes with no core
// entry, FAILED voids the debit, and each is acknowledged on
// money-out.core-acks.v1 through the same outbox.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"

	"fintech-ledger-playground/internal/config"
	"fintech-ledger-playground/internal/kafka"
	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/moneyout/contract"
	morepo "fintech-ledger-playground/internal/moneyout/repository"
	moservice "fintech-ledger-playground/internal/moneyout/service"
	"fintech-ledger-playground/internal/outbox"
	"fintech-ledger-playground/internal/payout"
	"fintech-ledger-playground/internal/startup"
	"fintech-ledger-playground/internal/worker"
)

func main() {
	// The container healthcheck: the runtime image has no shell or curl.
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(startup.Healthcheck("PAYOUT_HTTP_ADDR", ":8087"))
	}
	cfg, err := config.LoadPayout()
	log := logger.New(os.Stdout, cfg.LogLevel, cfg.ServiceName)
	slog.SetDefault(log)
	if err != nil {
		log.Error("invalid configuration", "event", "app.lifecycle", "outcome", "failure", "reason", "config_invalid", "error", err)
		os.Exit(1)
	}
	if err := run(cfg, log); err != nil {
		log.Error("payout-adapter exited with error", "event", "app.lifecycle", "outcome", "failure", "reason", "startup_failed", "error", err)
		os.Exit(1)
	}
}

func run(cfg config.PayoutConfig, log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx = logger.WithContext(ctx, log)

	db, err := startup.ConnectPostgres(ctx, log, cfg.DatabaseURL, 8)
	if err != nil {
		return err
	}
	defer db.Close()
	notifier := outbox.NewNotifier(db, 10*time.Millisecond)
	go notifier.Run(ctx)
	store := payout.NewStore(db).WithNotifier(notifier)
	svc := payout.NewService(store, payout.NewHTTPLedger(cfg.LedgerURL, cfg.LedgerToken, cfg.LedgerTimeout), payout.Config{
		RetryBase: cfg.RetryBase, RetryMax: cfg.RetryMax, FirstRetry: cfg.LedgerTimeout + cfg.RetryBase,
		InFlightMaxAge: cfg.InFlightMaxAge, HintClients: cfg.HintClients})

	producer, err := kafka.NewProducer(cfg.KafkaBrokers, contract.TopicCommands)
	if err != nil {
		return err
	}
	defer producer.Close()
	if err := producer.Connect(ctx, log); err != nil {
		return err
	}
	relay, err := outbox.NewRelay(morepo.NewOutboxRepoTable(db, "payout.outbox"), producer, outbox.RelayConfig{
		PollInterval: cfg.OutboxPoll, BatchSize: cfg.OutboxBatch, LagEvery: 30 * time.Second,
		Retention: cfg.OutboxRetention, PurgeBatch: 1000, MaxBackoff: 5 * time.Second, EscalateAfter: time.Minute,
		PublishTimeout: cfg.OutboxPublish,
	})
	if err != nil {
		return err
	}

	results, err := kafka.NewConsumer(cfg.KafkaBrokers, cfg.ResultsGroup, contract.TopicResults)
	if err != nil {
		return err
	}
	defer results.Close()
	if err := startup.Retry(ctx, log, "kafka", results.Ping); err != nil {
		return fmt.Errorf("connect kafka: %w", err)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { // every instance consumes: the group spreads the partitions
		defer wg.Done()
		_ = moservice.NewConsumer(results, moservice.HandlerFunc(svc.ApplyResult), 100*time.Millisecond, 5*time.Second).
			WithNames("payout_results_poll", "payout_results_commit", "payout.result_applied").Run(ctx)
	}()
	go func() {
		defer wg.Done()
		worker.NewRunner(db, payout.Jobs(relay.Run, relay.Purge, svc.Resume, svc.ResumeReleases, svc.CheckInFlight, cfg.OutboxPoll, cfg.ResumeInterval, cfg.InFlightCheck)...).Run(ctx)
	}()

	gin.SetMode(gin.ReleaseMode)
	router, err := payout.NewRouter(payout.Deps{Logger: log, Service: svc, Clients: cfg.Clients, TrustedProxies: cfg.TrustedProxies,
		Ready: func(ctx context.Context) error {
			return errors.Join(store.Ping(ctx), producer.Ping(ctx), results.Ping(ctx))
		}})
	if err != nil {
		return fmt.Errorf("router: %w", err)
	}
	srv := &http.Server{Addr: cfg.HTTPAddr, Handler: router, ReadHeaderTimeout: 5 * time.Second,
		ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelWarn)}
	err = startup.Serve(ctx, log, srv, cfg.ShutdownTimeout)
	stop()
	wg.Wait()
	return err
}
