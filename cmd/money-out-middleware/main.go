// Command money-out-middleware is the money-out router and journal
// (spec/money-out TRD): it consumes do_transfer commands from
// money-out.commands.v1 through the idempotency gate, keeps each transfer's
// state in its own database, journals every transition to
// money-out.journal.v1 through its outbox, and serves the read-only ops API.
// It routes each RECEIVED transfer with the rule chain in MOM_ROUTING_FILE,
// reloaded when the file changes (M4.1), and, with MOM_BANK_MIDDLEWARES set,
// dispatches signed attempts to the bank middlewares, retries, fails over,
// inquires open attempts and applies their bank events (M4.2), with a
// circuit breaker per bank middleware and rail (M4.3). It records the core's
// acknowledgement of each result from money-out.core-acks.v1 (M5.2). The
// leader job recon reconciles each business day at MOM_RECON_AT (WIB); run
// `money-out-middleware recon --date YYYY-MM-DD` to reconcile any date (M6.1),
// `money-out-middleware breaker ...` to force a circuit breaker,
// `money-out-middleware resolve ...` to resolve a NEEDS_MANUAL_REVIEW
// transfer, `money-out-middleware route drain|undrain ...` to take a
// route out of new routing, and `money-out-middleware policy add|list|retire
// ...` for a client's routing policies (RUNBOOK).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"

	"fintech-ledger-playground/internal/config"
	"fintech-ledger-playground/internal/kafka"
	"fintech-ledger-playground/internal/logger"
	moapi "fintech-ledger-playground/internal/moneyout/api"
	"fintech-ledger-playground/internal/moneyout/bmwclient"
	"fintech-ledger-playground/internal/moneyout/breaker"
	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/health"
	"fintech-ledger-playground/internal/moneyout/policy"
	"fintech-ledger-playground/internal/moneyout/recon"
	"fintech-ledger-playground/internal/moneyout/repository"
	"fintech-ledger-playground/internal/moneyout/routing"
	"fintech-ledger-playground/internal/moneyout/service"
	"fintech-ledger-playground/internal/moneyout/signing"
	"fintech-ledger-playground/internal/outbox"
	"fintech-ledger-playground/internal/startup"
	"fintech-ledger-playground/internal/worker"
)

func main() {
	// The container healthcheck: the runtime image has no shell or curl.
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(startup.Healthcheck("MOM_HTTP_ADDR", ":8085"))
	}
	cfg, err := config.LoadMoneyOut()
	log := logger.New(os.Stdout, cfg.LogLevel, cfg.ServiceName)
	slog.SetDefault(log)
	if err != nil {
		log.Error("invalid configuration", "event", "app.lifecycle", "outcome", "failure", "reason", "config_invalid", "error", err)
		os.Exit(1)
	}
	if len(os.Args) > 1 && os.Args[1] == "recon" {
		os.Exit(reconCLI(cfg, log, os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "breaker" {
		os.Exit(breakerCLI(cfg, log, os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "resolve" {
		os.Exit(resolveCLI(cfg, log, os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "route" {
		os.Exit(routeCLI(cfg, log, os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "policy" {
		os.Exit(policyCLI(cfg, log, os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "routing" {
		os.Exit(routingCLI(cfg, log, os.Args[2:]))
	}
	if err := run(cfg, log); err != nil {
		log.Error("money-out-middleware exited with error", "event", "app.lifecycle", "outcome", "failure", "reason", "startup_failed", "error", err)
		os.Exit(1)
	}
}

func run(cfg config.MoneyOutConfig, log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx = logger.WithContext(ctx, log)

	db, err := startup.ConnectPostgres(ctx, log, cfg.DatabaseURL, 16)
	if err != nil {
		return err
	}
	defer db.Close()
	notifier := outbox.NewNotifier(db, 10*time.Millisecond)
	go notifier.Run(ctx)
	store := repository.NewStore(db).WithNotifier(notifier)
	breakers := service.NewBreakers(store, cfg.Breaker)
	th := health.DefaultThresholds
	th.Window = cfg.HealthWindow
	var routes *routing.Watcher
	routeHealth := health.NewSnapshot(store, func() *routing.Config { return routes.Chain().Config() }, breakers, th)

	// No routing, no start: there's no previous chain to fall back on.
	// Every instance: the client policies the engine v2 applies (orchestrator
	// O4). Loaded before anything routes, so no transfer is routed without
	// a hard pin that exists (Review Focus 3); Run keeps it current.
	policies := policy.NewCache(store)
	if err := policies.Reload(ctx); err != nil {
		return fmt.Errorf("client policies: %w", err)
	}
	routes, err = routing.NewWatcher(ctx, cfg.RoutingFile, routing.Deps{Breakers: breakers, Health: routeHealth, Usage: routeHealth,
		Policies: policies, StaleDispatch: cfg.StaleDispatch})
	if err != nil {
		return err
	}

	producer, err := kafka.NewProducer(cfg.KafkaBrokers, contract.TopicJournal)
	if err != nil {
		return err
	}
	defer producer.Close()
	if err := producer.Connect(ctx, log); err != nil {
		return err
	}
	relay, err := outbox.NewRelay(repository.NewOutboxRepo(db), producer, outbox.RelayConfig{
		PollInterval: cfg.OutboxPoll, BatchSize: cfg.OutboxBatch, LagEvery: 30 * time.Second,
		Retention: cfg.OutboxRetention, PurgeBatch: 1000, MaxBackoff: 5 * time.Second, EscalateAfter: time.Minute,
		PublishTimeout: cfg.OutboxPublish,
	})
	if err != nil {
		return err
	}

	consumer, err := kafka.NewConsumer(cfg.KafkaBrokers, cfg.Group, contract.TopicCommands)
	if err != nil {
		return err
	}
	defer consumer.Close()
	if err := startup.Retry(ctx, log, "kafka", consumer.Ping); err != nil {
		return fmt.Errorf("connect kafka: %w", err)
	}

	jobs := []worker.Job{
		{Name: "outbox_relay", Interval: cfg.OutboxPoll, Run: relay.Run},
		{Name: "outbox_purge", Interval: 10 * time.Minute, Run: relay.Purge},
		{Name: "router", Interval: 200 * time.Millisecond, Run: service.NewRouter(store, routes, time.Now).WithMode(service.RoutingMode(cfg.RoutingMode)).
			WithDeferRecheck(cfg.DeferRecheck).Run},
	}
	coreAcks, err := kafka.NewConsumer(cfg.KafkaBrokers, cfg.CoreAcksGroup, contract.TopicCoreAcks)
	if err != nil {
		return err
	}
	defer coreAcks.Close()
	var bankEvents *kafka.Consumer
	var dispatch *service.Dispatch
	var bmwInquirer service.BankInquirer
	if len(cfg.BankMiddlewares) > 0 {
		key, err := signing.ParsePrivateKey(cfg.SigningKey)
		if err != nil {
			return fmt.Errorf("MOM_SIGNING_KEY: %w", err)
		}
		client := bmwclient.New(signing.NewSigner(cfg.SigningKID, key), cfg.BankMiddlewares, &http.Client{Timeout: cfg.BMWTimeout})
		bmwInquirer = client
		dispatch = service.NewDispatch(store, routes, client, service.DispatchConfig{InquiryInterval: cfg.InquiryInterval,
			InquiryFor: cfg.InquiryFor, StaleDispatch: cfg.StaleDispatch, RetryBase: cfg.RetryBase, RetryMax: cfg.RetryMax, DeferRecheck: cfg.DeferRecheck,
			RunWait: cfg.DispatchWait, PoolPatience: cfg.PoolPatience}).
			WithBreakers(breakers).WithMode(service.RoutingMode(cfg.RoutingMode))
		jobs = append(jobs,
			worker.Job{Name: "dispatcher", Interval: 200 * time.Millisecond, Run: dispatch.RunDispatch},
			worker.Job{Name: "inquiries", Interval: min(cfg.InquiryInterval, time.Second), Run: dispatch.RunInquiries})
		if bankEvents, err = kafka.NewConsumer(cfg.KafkaBrokers, cfg.BankEventsGroup, contract.TopicBankEvents); err != nil {
			return err
		}
		defer bankEvents.Close()
	} else {
		log.WarnContext(ctx, "MOM_BANK_MIDDLEWARES is empty: transfers are routed but not dispatched", "event", "app.lifecycle",
			"outcome", "success", "dispatch", false)
	}

	var inquirer service.BankInquirer
	if dispatch != nil {
		inquirer = bmwInquirer
	}
	rec := newReconciler(cfg, store, routes, inquirer)
	jobs = append(jobs, worker.Job{Name: "recon", Interval: time.Minute, Run: rec.RunDue},
		worker.Job{Name: "route_stats", Interval: cfg.HealthInterval, Run: health.NewJob(store).Run})

	var wg sync.WaitGroup
	wg.Add(7)
	go func() {
		defer wg.Done()
		policies.Run(ctx, cfg.PolicyReload)
	}()
	go func() { // every instance: the health snapshot (O1.3; the ops API, and the route_drained filter and the scorers, O2.2)
		defer wg.Done()
		routeHealth.RunRefresh(ctx, cfg.HealthInterval)
	}()
	go func() { // every instance consumes: the group spreads the partitions
		defer wg.Done()
		_ = service.NewConsumer(coreAcks, service.HandlerFunc(service.NewCoreAcks(store).Receive), 100*time.Millisecond, 5*time.Second).
			WithNames("money_out_core_acks_poll", "money_out_core_acks_commit", "transfer.core_ack").Run(ctx)
	}()
	go func() {
		defer wg.Done()
		routes.Run(ctx, cfg.RoutingReload)
	}()
	go func() { // every instance: the breaker_open rule reads it
		defer wg.Done()
		breakers.RunRefresh(ctx, time.Second)
	}()
	go func() {
		defer wg.Done()
		worker.NewRunner(db, jobs...).Run(ctx)
	}()
	if bankEvents != nil { // every instance consumes: the group spreads the partitions
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = service.NewConsumer(bankEvents, service.HandlerFunc(dispatch.ReceiveBankEvent), 100*time.Millisecond, 5*time.Second).
				WithNames("money_out_bank_events_poll", "money_out_bank_events_commit", "transfer.bank_event").Run(ctx)
		}()
	}
	go func() {
		defer wg.Done()
		_ = service.NewConsumer(consumer, service.NewIntake(store).
			WithClasses(func() *routing.Config { return routes.Chain().Config() }, cfg.InquiryFor), 100*time.Millisecond, 5*time.Second).Run(ctx)
	}()
	log.InfoContext(ctx, "money-out-middleware consuming", "event", "app.lifecycle", "outcome", "success",
		"topic", contract.TopicCommands, "group", cfg.Group, "routing_mode", cfg.RoutingMode)

	gin.SetMode(gin.ReleaseMode)
	pairs := func() [][2]string {
		var out [][2]string
		for _, b := range routes.Chain().Config().BankMiddlewares {
			for _, r := range b.Rails {
				out = append(out, [2]string{b.Name, r})
			}
		}
		return out
	}
	router, err := moapi.NewRouter(moapi.Deps{Logger: log, Transfers: store, TrustedProxies: cfg.TrustedProxies, Clients: cfg.Clients,
		Breakers: breakers, Pairs: pairs, Recon: store, Health: routeHealth, SLA: store,
		Simulator: &moapi.Simulator{Routes: routes, Deps: routing.Deps{Breakers: breakers, Health: routeHealth, Usage: routeHealth,
			Policies: policies}},
		Ready: func(ctx context.Context) error { return errors.Join(db.Ping(ctx), consumer.Ping(ctx)) }})
	if err != nil {
		return err
	}
	srv := &http.Server{Addr: cfg.HTTPAddr, Handler: router, ReadHeaderTimeout: 5 * time.Second,
		ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelWarn)}
	err = startup.Serve(ctx, log, srv, cfg.ShutdownTimeout)
	stop()
	wg.Wait() // finish the current command; an uncommitted batch is redelivered
	return err
}

// newReconciler builds the daily reconciliation: check 1 with the bank
// middlewares when dispatch is on, check 2's core comparison when
// MOM_LEDGER_URL is set, and the Kafka checks always.
func newReconciler(cfg config.MoneyOutConfig, store *repository.Store, routes *routing.Watcher, banks service.BankInquirer) *service.Reconciler {
	rec := service.NewReconciler(store, service.ReconConfig{At: cfg.ReconAt, StaleAfter: cfg.ReconStaleAfter, AckAfter: cfg.ReconAckAfter,
		JournalSettle: cfg.ReconJournalSettle}).WithTopics(recon.NewKafkaTopics(cfg.KafkaBrokers))
	if banks != nil {
		rec.WithBanks(banks, func(bmw string) time.Duration { return routes.Chain().Config().InquiryLookback(bmw) })
	}
	if cfg.LedgerURL != "" {
		rec.WithCore(recon.NewHTTPCore(cfg.LedgerURL, cfg.LedgerToken, cfg.LedgerTimeout))
	}
	return rec
}

// reconCLI is `money-out-middleware recon --date YYYY-MM-DD`: one run of a
// business date, its report printed as JSON. Exit 0 when the run finished
// (with or without exceptions), 1 when it couldn't, 2 for bad arguments.
func reconCLI(cfg config.MoneyOutConfig, log *slog.Logger, args []string) int {
	fs := flag.NewFlagSet("recon", flag.ContinueOnError)
	date := fs.String("date", "", "business date to reconcile, YYYY-MM-DD (WIB); default yesterday")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	d := time.Now().In(service.WIB).AddDate(0, 0, -1)
	if *date != "" {
		var err error
		if d, err = time.ParseInLocation(time.DateOnly, *date, service.WIB); err != nil {
			fmt.Fprintln(os.Stderr, "recon: --date must be YYYY-MM-DD")
			return 2
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx = logger.WithContext(ctx, log)
	db, err := startup.ConnectPostgres(ctx, log, cfg.DatabaseURL, 4)
	if err != nil {
		log.ErrorContext(ctx, "reconciliation failed", "event", "transfer.recon", "outcome", "failure", "reason", "pg_error", "error", err)
		return 1
	}
	defer db.Close()
	store := repository.NewStore(db)
	routes, err := routing.NewWatcher(ctx, cfg.RoutingFile, routing.Deps{})
	if err != nil {
		log.ErrorContext(ctx, "reconciliation failed", "event", "app.lifecycle", "outcome", "failure", "reason", "startup_failed", "error", err)
		return 1
	}
	var banks service.BankInquirer
	if len(cfg.BankMiddlewares) > 0 {
		key, err := signing.ParsePrivateKey(cfg.SigningKey)
		if err != nil {
			log.ErrorContext(ctx, "reconciliation failed", "event", "app.lifecycle", "outcome", "failure", "reason", "config_invalid",
				"error", fmt.Errorf("MOM_SIGNING_KEY: %w", err))
			return 1
		}
		banks = bmwclient.New(signing.NewSigner(cfg.SigningKID, key), cfg.BankMiddlewares, &http.Client{Timeout: cfg.BMWTimeout})
	}
	rep, err := newReconciler(cfg, store, routes, banks).Run(ctx, d, "cli")
	if err != nil {
		return 1 // logged by the run
	}
	out, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(out))
	return 0
}

// breakerCLI is `money-out-middleware breaker --bank-middleware NAME --rail
// RAIL --state OPEN|CLOSED --by WHO` (RUNBOOK): an operator forces a circuit
// breaker, journaled and logged with who. It prints the breaker's state.
// Exit 0 on success, 1 when it couldn't, 2 for bad arguments.
func breakerCLI(cfg config.MoneyOutConfig, log *slog.Logger, args []string) int {
	fs := flag.NewFlagSet("breaker", flag.ContinueOnError)
	bmw := fs.String("bank-middleware", "", "the bank middleware, as routing.yaml names it")
	rail := fs.String("rail", "", "the rail, e.g. BIFAST")
	state := fs.String("state", "", "OPEN or CLOSED")
	by := fs.String("by", "", "who forces it (logged and journaled)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *bmw == "" || !contract.ValidRail(*rail) || (*state != "OPEN" && *state != "CLOSED") || *by == "" {
		fmt.Fprintln(os.Stderr, "breaker: --bank-middleware, --rail, --state OPEN|CLOSED and --by are required")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx = logger.WithContext(ctx, log)
	db, err := startup.ConnectPostgres(ctx, log, cfg.DatabaseURL, 2)
	if err != nil {
		return 1
	}
	defer db.Close()
	store := repository.NewStore(db)
	b := service.NewBreakers(store, cfg.Breaker)
	changed, err := b.Force(ctx, *bmw, *rail, breaker.State(*state), *by)
	if err != nil {
		fmt.Fprintln(os.Stderr, "breaker:", err)
		return 1
	}
	fmt.Printf("%s/%s %s (changed: %v)\n", *bmw, *rail, *state, changed)
	return 0
}

// resolveCLI is `money-out-middleware resolve --transfer ID --status
// SUCCEEDED|FAILED [--reason REASON] [--bank-reference REF] --by WHO`
// (RUNBOOK): an operator finishes a NEEDS_MANUAL_REVIEW transfer once the
// bank's answer is known. Exit 0 on success, 1 when it couldn't (not parked,
// unknown), 2 for bad arguments.
func resolveCLI(cfg config.MoneyOutConfig, log *slog.Logger, args []string) int {
	fs := flag.NewFlagSet("resolve", flag.ContinueOnError)
	id := fs.String("transfer", "", "the transfer_id")
	status := fs.String("status", "", "SUCCEEDED or FAILED, as the bank answered")
	reason := fs.String("reason", "", "for FAILED: a P§2.4 reason, e.g. BANK_REJECTED")
	ref := fs.String("bank-reference", "", "the bank's reference, if MOM has none")
	by := fs.String("by", "", "who resolves it (logged and journaled)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx = logger.WithContext(ctx, log)
	db, err := startup.ConnectPostgres(ctx, log, cfg.DatabaseURL, 2)
	if err != nil {
		return 1
	}
	defer db.Close()
	// No relay notifier here: the running relay picks the result up on its next poll.
	t, err := service.Resolve(ctx, repository.NewStore(db), service.Resolution{TransferID: *id,
		Status: contract.Status(*status), Reason: contract.Reason(*reason), BankReference: *ref, Actor: *by})
	switch {
	case errors.Is(err, service.ErrInvalidResolution):
		fmt.Fprintln(os.Stderr, err)
		return 2
	case err != nil:
		fmt.Fprintln(os.Stderr, "resolve:", err)
		return 1
	}
	fmt.Printf("%s %s (version %d, core_ack %s)\n", t.ID, t.State, t.Version, t.CoreAck)
	return 0
}

// routeCLI is `money-out-middleware route drain|undrain BMW/RAIL --by WHO
// --reason WHY` (RUNBOOK, orchestrator T§11.1): takes a route out of new
// routing, or puts it back, without forcing its breaker; journaled as
// RouteHealthChanged with who and why. Every instance's routing skips a
// drained route from its next health refresh (MOM_HEALTH_INTERVAL);
// inquiries continue. Exit 0 on success, 1 when it couldn't, 2 for bad
// arguments.
func routeCLI(cfg config.MoneyOutConfig, log *slog.Logger, args []string) int {
	usage := "route: drain|undrain BANK_MIDDLEWARE/RAIL --by WHO --reason WHY (10-500 characters)"
	if len(args) < 2 || (args[0] != "drain" && args[0] != "undrain") {
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	bmw, rail, ok := strings.Cut(args[1], "/")
	fs := flag.NewFlagSet("route", flag.ContinueOnError)
	by := fs.String("by", "", "who drains it (journaled and logged)")
	reason := fs.String("reason", "", "why, 10-500 characters (journaled, never logged)")
	if err := fs.Parse(args[2:]); err != nil || !ok {
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx = logger.WithContext(ctx, log)
	routes, err := routing.NewWatcher(ctx, cfg.RoutingFile, routing.Deps{})
	if err != nil {
		fmt.Fprintln(os.Stderr, "route:", err)
		return 1
	}
	known := func(b, r string) bool {
		for _, m := range routes.Chain().Config().BankMiddlewares {
			if m.Name == b && slices.Contains(m.Rails, r) {
				return true
			}
		}
		return false
	}
	db, err := startup.ConnectPostgres(ctx, log, cfg.DatabaseURL, 2)
	if err != nil {
		return 1
	}
	defer db.Close()
	changed, err := health.Drain(ctx, repository.NewStore(db), health.DrainRequest{BankMiddleware: bmw, Rail: rail, Drain: args[0] == "drain",
		By: *by, Reason: *reason, Known: known}, time.Now())
	switch {
	case errors.Is(err, health.ErrInvalidDrain):
		fmt.Fprintln(os.Stderr, err)
		return 2
	case err != nil:
		fmt.Fprintln(os.Stderr, "route:", err)
		return 1
	}
	fmt.Printf("%s/%s %sed (changed: %v)\n", bmw, rail, args[0], changed)
	return 0
}

// routingCLI is `routing simulate --file NEW.yaml --replay YYYY-MM-DD`
// (orchestrator O2.5, RUNBOOK): that day's routed transfers through the
// live MOM_ROUTING_FILE and the candidate, each with the route health of its
// own routing time, and how many first routes would change. Read-only.
func routingCLI(cfg config.MoneyOutConfig, log *slog.Logger, args []string) int {
	usage := "routing: simulate --file NEW.yaml --replay YYYY-MM-DD [--engine v1|v2] [--json]"
	if len(args) < 1 || args[0] != "simulate" {
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	fs := flag.NewFlagSet("routing simulate", flag.ContinueOnError)
	file := fs.String("file", "", "the candidate routing.yaml")
	replay := fs.String("replay", "", "the WIB business date to replay")
	engine := fs.String("engine", "", "v1 or v2; default: the engine MOM_ROUTING_MODE acts with")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	if err := fs.Parse(args[1:]); err != nil || *file == "" || *replay == "" {
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	day, err := time.ParseInLocation(time.DateOnly, *replay, service.WIB)
	if err != nil {
		fmt.Fprintln(os.Stderr, "routing simulate: --replay must be YYYY-MM-DD")
		return 2
	}
	mode := routing.ModeV1
	switch {
	case *engine == "v2", *engine == "" && cfg.RoutingMode == string(service.RoutingActive):
		mode = routing.ModeV2
	case *engine != "" && *engine != "v1":
		fmt.Fprintln(os.Stderr, "routing simulate: --engine must be v1 or v2")
		return 2
	}
	live, err := os.ReadFile(cfg.RoutingFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, "routing simulate: live config:", err)
		return 1
	}
	cand, err := os.ReadFile(*file)
	if err != nil {
		fmt.Fprintln(os.Stderr, "routing simulate: candidate config:", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx = logger.WithContext(ctx, log)
	db, err := startup.ConnectPostgres(ctx, log, cfg.DatabaseURL, 2)
	if err != nil {
		return 1
	}
	defer db.Close()
	rep, err := service.Replay(ctx, repository.NewStore(db), service.ReplayInput{Live: live, Candidate: cand, Mode: mode, Day: day,
		Window: cfg.HealthWindow})
	if err != nil {
		fmt.Fprintln(os.Stderr, "routing simulate:", err)
		return 1
	}
	if *asJSON {
		out, _ := json.MarshalIndent(rep, "", "  ")
		fmt.Println(string(out))
		return 0
	}
	fmt.Print(rep.Text())
	return 0
}

// policyCLI is `money-out-middleware policy add|list|retire` (orchestrator
// T§7.2, O4.1, RUNBOOK): a client's routing policies, each change with who
// and why, journaled as PolicyChanged and picked up by every instance
// within about a second (NOTIFY policy_changed, else MOM_POLICY_RELOAD).
// Exit 0 on success, 1 when it couldn't, 2 for bad arguments or a policy
// the operator must correct (a conflict included).
func policyCLI(cfg config.MoneyOutConfig, log *slog.Logger, args []string) int {
	usage := `policy: add --client ID --kind pin|prefer|exclude [--mode hard|soft] [--on-unavailable defer|fail]
             [--bank-middlewares A,B] [--rails R1,R2] --valid-until YYYY-MM-DD|RFC3339 [--valid-from RFC3339]
             [--beneficiary-bank CODE] [--service-class CLASS] [--amount-min N] [--amount-max N] --by WHO --reason WHY
        list [--client ID] [--all] [--json]
        retire POLICY_ID --by WHO --reason WHY`
	if len(args) < 1 || (args[0] != "add" && args[0] != "list" && args[0] != "retire") {
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	fs := flag.NewFlagSet("policy "+args[0], flag.ContinueOnError)
	var (
		p                     policy.Policy
		kind, mode, onUnavail string
		bmws, rails           string
		until, from           string
		amountMin, amountMax  int64 = -1, -1
		all, asJSON           bool
		by, reason, client    string
	)
	fs.StringVar(&by, "by", "", "who (journaled and logged)")
	fs.StringVar(&reason, "reason", "", "why, 10-500 characters (journaled, never logged)")
	fs.StringVar(&client, "client", "", "the payout-adapter client")
	rest := args[1:]
	switch args[0] {
	case "add":
		fs.StringVar(&kind, "kind", "", "pin, prefer or exclude")
		fs.StringVar(&mode, "mode", "", "a pin's: hard (never another route) or soft (others only when these are down)")
		fs.StringVar(&onUnavail, "on-unavailable", "", "a hard pin's, every pinned route down: defer (default) or fail")
		fs.StringVar(&bmws, "bank-middlewares", "", "comma separated; empty = any")
		fs.StringVar(&rails, "rails", "", "comma separated; empty = any")
		fs.StringVar(&until, "valid-until", "", "YYYY-MM-DD (through that WIB day) or RFC3339")
		fs.StringVar(&from, "valid-from", "", "RFC3339; default now")
		fs.StringVar(&p.Match.BeneficiaryBank, "beneficiary-bank", "", "only transfers to this bank code")
		fs.StringVar(&p.Match.ServiceClass, "service-class", "", "only this service class")
		fs.Int64Var(&amountMin, "amount-min", -1, "only amounts from this, minor units, inclusive")
		fs.Int64Var(&amountMax, "amount-max", -1, "only amounts up to this, minor units, inclusive")
	case "list":
		fs.BoolVar(&all, "all", false, "also retired and expired policies")
		fs.BoolVar(&asJSON, "json", false, "print JSON")
	case "retire":
		if len(rest) < 1 {
			fmt.Fprintln(os.Stderr, usage)
			return 2
		}
		p.ID, rest = rest[0], rest[1:]
	}
	if err := fs.Parse(rest); err != nil || fs.NArg() > 0 {
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	now := time.Now()
	if args[0] == "add" {
		var err error
		if p.ValidUntil, err = parseUntil(until); err != nil && until != "" {
			fmt.Fprintln(os.Stderr, "policy add: --valid-until:", err)
			return 2
		}
		if from != "" {
			if p.ValidFrom, err = time.Parse(time.RFC3339, from); err != nil {
				fmt.Fprintln(os.Stderr, "policy add: --valid-from must be RFC3339")
				return 2
			}
		}
		if amountMin != -1 {
			p.Match.AmountMin = &amountMin
		}
		if amountMax != -1 {
			p.Match.AmountMax = &amountMax
		}
		p.ClientID, p.Kind, p.Mode, p.OnUnavailable = client, policy.Kind(kind), policy.Mode(mode), policy.OnUnavailable(onUnavail)
		p.BankMiddlewares, p.Rails, p.CreatedBy, p.Reason = splitComma(bmws), splitComma(rails), by, reason
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx = logger.WithContext(ctx, log)
	var routes []policy.Route
	if args[0] == "add" {
		w, err := routing.NewWatcher(ctx, cfg.RoutingFile, routing.Deps{})
		if err != nil {
			fmt.Fprintln(os.Stderr, "policy:", err)
			return 1
		}
		for _, b := range w.Chain().Config().BankMiddlewares {
			for _, r := range b.Rails {
				routes = append(routes, policy.Route{BankMiddleware: b.Name, Rail: r})
			}
		}
	}
	db, err := startup.ConnectPostgres(ctx, log, cfg.DatabaseURL, 2)
	if err != nil {
		return 1
	}
	defer db.Close()
	svc := service.NewPolicies(repository.NewStore(db))
	switch args[0] {
	case "add":
		p, err = svc.Add(ctx, p, policy.Env{Now: now, MaxDays: cfg.PolicyMaxDays, Routes: routes})
		if err == nil {
			fmt.Printf("added %s: %s\n", p.ID, describePolicy(p))
		}
	case "retire":
		var changed bool
		p, changed, err = svc.Retire(ctx, p.ID, by, reason, now)
		if err == nil {
			fmt.Printf("retired %s (changed: %v)\n", p.ID, changed)
		}
	case "list":
		var ps []policy.Policy
		if ps, err = svc.List(ctx, client, all, now); err == nil {
			if asJSON {
				out, _ := json.MarshalIndent(ps, "", "  ")
				fmt.Println(string(out))
			}
			for _, p := range ps {
				if !asJSON {
					fmt.Printf("%s  %s\n", p.ID, describePolicy(p))
				}
			}
		}
	}
	switch {
	case errors.Is(err, service.ErrInvalidPolicy), errors.Is(err, service.ErrPolicyConflict):
		fmt.Fprintln(os.Stderr, err)
		return 2
	case err != nil:
		fmt.Fprintln(os.Stderr, "policy:", err)
		return 1
	}
	return 0
}

// parseUntil reads --valid-until: a date means through that WIB day (until
// the next midnight WIB); otherwise RFC3339.
func parseUntil(s string) (time.Time, error) {
	if d, err := time.ParseInLocation(time.DateOnly, s, service.WIB); err == nil {
		return d.AddDate(0, 0, 1), nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, errors.New("must be YYYY-MM-DD or RFC3339")
	}
	return t, nil
}

func splitComma(s string) []string {
	var out []string
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

// describePolicy is one line of `policy list`, without the reason text.
func describePolicy(p policy.Policy) string {
	orAny := func(l []string) string {
		if len(l) == 0 {
			return "any"
		}
		return strings.Join(l, ",")
	}
	what := string(p.Kind)
	if p.Mode != "" {
		what += " " + string(p.Mode)
	}
	if p.OnUnavailable != "" {
		what += " (" + string(p.OnUnavailable) + ")"
	}
	line := fmt.Sprintf("client=%s %s bank_middlewares=%s rails=%s valid=%s..%s by=%s", p.ClientID, what, orAny(p.BankMiddlewares),
		orAny(p.Rails), p.ValidFrom.In(service.WIB).Format(time.DateTime), p.ValidUntil.In(service.WIB).Format(time.DateTime), p.CreatedBy)
	if m, _ := json.Marshal(p.Match); string(m) != "{}" {
		line += " match=" + string(m)
	}
	if p.Retired() {
		line += fmt.Sprintf(" RETIRED %s by=%s", p.RetiredAt.In(service.WIB).Format(time.DateTime), p.RetiredBy)
	}
	return line
}
