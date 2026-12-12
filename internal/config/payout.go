package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"time"
)

// PayoutConfig is payout-adapter's configuration (spec/money-out TRD §2.1):
// the core's outbound port. Its database is the core's (schema payout), and
// it reaches the ledger only through ledger-api, as client payout.
type PayoutConfig struct {
	ServiceName     string
	HTTPAddr        string           // PAYOUT_HTTP_ADDR: POST /internal/v1/payouts, /healthz, /readyz
	DatabaseURL     string           // PAYOUT_DATABASE_URL (required): the core database
	Clients         []MoneyOutClient // PAYOUT_CLIENTS (required): who may request payouts
	HintClients     []string         // PAYOUT_ROUTE_HINT_CLIENTS: the clients that may send a routing_hint (orchestrator O4.4); none by default
	LedgerURL       string           // PAYOUT_LEDGER_URL (required): ledger-api's internal API
	LedgerToken     string           // PAYOUT_LEDGER_TOKEN or PAYOUT_LEDGER_TOKEN_FILE: client payout's token
	LedgerTimeout   time.Duration    // PAYOUT_LEDGER_TIMEOUT: one call to ledger-api
	ResumeInterval  time.Duration    // PAYOUT_RESUME_INTERVAL: how often unsettled debits are retried
	RetryBase       time.Duration    // PAYOUT_RETRY_BASE: the first retry's delay
	RetryMax        time.Duration    // PAYOUT_RETRY_MAX: the longest
	LogLevel        slog.Level
	ShutdownTimeout time.Duration
	TrustedProxies  []string
	KafkaBrokers    []string
	ResultsGroup    string        // PAYOUT_RESULTS_GROUP: consumer group on money-out.results.v1 (M5.2)
	OutboxPoll      time.Duration // OUTBOX_POLL_INTERVAL
	OutboxBatch     int           // OUTBOX_BATCH_SIZE
	OutboxRetention time.Duration // OUTBOX_RETENTION
	OutboxPublish   time.Duration // OUTBOX_PUBLISH_TIMEOUT
	InFlightMaxAge  time.Duration // PAYOUT_IN_FLIGHT_MAX_AGE: money in flight longer than this is an error (S4)
	InFlightCheck   time.Duration // PAYOUT_IN_FLIGHT_CHECK: how often the money in flight is checked
}

func LoadPayout() (PayoutConfig, error) {
	var errs []error
	cfg := PayoutConfig{
		ServiceName:    getEnv("SERVICE_NAME", "payout-adapter"),
		HTTPAddr:       getEnv("PAYOUT_HTTP_ADDR", ":8087"),
		DatabaseURL:    os.Getenv("PAYOUT_DATABASE_URL"),
		LedgerURL:      strings.TrimRight(os.Getenv("PAYOUT_LEDGER_URL"), "/"),
		LedgerToken:    os.Getenv("PAYOUT_LEDGER_TOKEN"),
		TrustedProxies: splitList(os.Getenv("TRUSTED_PROXIES")),
		KafkaBrokers:   splitList(getEnv("KAFKA_BROKERS", "localhost:9094")),
		ResultsGroup:   getEnv("PAYOUT_RESULTS_GROUP", "payout-adapter-results"),
	}
	if cfg.DatabaseURL == "" {
		errs = append(errs, errors.New("PAYOUT_DATABASE_URL is required"))
	}
	if clients, err := ParsePayoutClients(os.Getenv("PAYOUT_CLIENTS")); err != nil {
		errs = append(errs, err)
	} else {
		cfg.Clients = clients
	}
	cfg.HintClients = splitList(os.Getenv("PAYOUT_ROUTE_HINT_CLIENTS"))
	for _, id := range cfg.HintClients {
		known := false
		for _, c := range cfg.Clients {
			known = known || c.ID == id
		}
		if !known {
			errs = append(errs, fmt.Errorf("PAYOUT_ROUTE_HINT_CLIENTS: %q is not a client in PAYOUT_CLIENTS", id))
		}
	}
	if cfg.LedgerURL == "" {
		errs = append(errs, errors.New("PAYOUT_LEDGER_URL is required"))
	} else if u, err := url.Parse(cfg.LedgerURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		errs = append(errs, errors.New("PAYOUT_LEDGER_URL must be an http(s) URL"))
	}
	if f := os.Getenv("PAYOUT_LEDGER_TOKEN_FILE"); cfg.LedgerToken == "" && f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			errs = append(errs, fmt.Errorf("PAYOUT_LEDGER_TOKEN_FILE: %w", err))
		}
		cfg.LedgerToken = strings.TrimSpace(string(b))
	}
	if cfg.LedgerToken == "" {
		errs = append(errs, errors.New("PAYOUT_LEDGER_TOKEN or PAYOUT_LEDGER_TOKEN_FILE is required"))
	}
	if len(cfg.KafkaBrokers) == 0 {
		errs = append(errs, errors.New("KAFKA_BROKERS is required"))
	}
	if err := cfg.LogLevel.UnmarshalText([]byte(getEnv("LOG_LEVEL", "info"))); err != nil {
		errs = append(errs, fmt.Errorf("LOG_LEVEL: %w", err))
	}
	var err error
	if cfg.OutboxBatch, err = getInt("OUTBOX_BATCH_SIZE", 500); err != nil {
		errs = append(errs, err)
	} else if cfg.OutboxBatch < 1 || cfg.OutboxBatch > 10000 {
		errs = append(errs, errors.New("OUTBOX_BATCH_SIZE must be between 1 and 10000"))
	}
	for _, d := range []struct {
		dst *time.Duration
		key string
		def time.Duration
	}{
		{&cfg.LedgerTimeout, "PAYOUT_LEDGER_TIMEOUT", 5 * time.Second},
		{&cfg.ResumeInterval, "PAYOUT_RESUME_INTERVAL", time.Second},
		{&cfg.RetryBase, "PAYOUT_RETRY_BASE", time.Second},
		{&cfg.RetryMax, "PAYOUT_RETRY_MAX", 30 * time.Second},
		{&cfg.OutboxPoll, "OUTBOX_POLL_INTERVAL", 200 * time.Millisecond},
		{&cfg.OutboxRetention, "OUTBOX_RETENTION", 72 * time.Hour},
		{&cfg.OutboxPublish, "OUTBOX_PUBLISH_TIMEOUT", 10 * time.Second},
		{&cfg.ShutdownTimeout, "SHUTDOWN_TIMEOUT", 15 * time.Second},
		{&cfg.InFlightMaxAge, "PAYOUT_IN_FLIGHT_MAX_AGE", 2 * time.Hour},
		{&cfg.InFlightCheck, "PAYOUT_IN_FLIGHT_CHECK", time.Minute},
	} {
		if *d.dst, err = getDuration(d.key, d.def); err != nil {
			errs = append(errs, err)
		} else if *d.dst <= 0 {
			errs = append(errs, fmt.Errorf("%s must be positive", d.key))
		}
	}
	if cfg.RetryMax < cfg.RetryBase {
		errs = append(errs, errors.New("PAYOUT_RETRY_MAX must be at least PAYOUT_RETRY_BASE"))
	}
	return cfg, errors.Join(errs...)
}
