// Package config loads runtime configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"fintech-ledger-playground/internal/moneyout/breaker"
)

type Config struct {
	ServiceName    string
	HTTPAddr       string
	DatabaseURL    string
	RedisAddr      string
	RedisUsername  string // REDIS_USERNAME: this service's Redis ACL user (docker-compose.yml)
	RedisPassword  string
	RedisDB        int
	BcryptCost     int
	LogLevel       slog.Level
	TrustedProxies []string
	// ConsoleToken (CONSOLE_PROXY_TOKEN): ledger-console's X-Console-Client-IP
	// is trusted when it carries this token; "" ignores it. Never logged.
	ConsoleToken    string
	ShutdownTimeout time.Duration
	// LoginIPFailures (IAM_LOGIN_IP_FAILURES, default 20) failed logins from
	// one client address within LoginIPWindow (IAM_LOGIN_IP_WINDOW, default
	// 10m) refuse that address's logins until the window ends (IAM phase H).
	// 0 turns the limit off.
	LoginIPFailures int
	LoginIPWindow   time.Duration
}

func Load() (Config, error) {
	var errs []error

	cfg := Config{
		ServiceName:     getEnv("SERVICE_NAME", "iam-api"),
		HTTPAddr:        getEnv("HTTP_ADDR", ":8080"),
		DatabaseURL:     os.Getenv("DATABASE_URL"),
		RedisAddr:       getEnv("REDIS_ADDR", "localhost:6379"),
		RedisUsername:   os.Getenv("REDIS_USERNAME"),
		RedisPassword:   os.Getenv("REDIS_PASSWORD"),
		TrustedProxies:  splitList(os.Getenv("TRUSTED_PROXIES")),
		ConsoleToken:    os.Getenv("CONSOLE_PROXY_TOKEN"),
		ShutdownTimeout: 15 * time.Second,
	}

	if cfg.DatabaseURL == "" {
		errs = append(errs, errors.New("DATABASE_URL is required"))
	}

	var err error
	if cfg.RedisDB, err = getInt("REDIS_DB", 0); err != nil {
		errs = append(errs, err)
	}
	if cfg.BcryptCost, err = getInt("BCRYPT_COST", 12); err != nil {
		errs = append(errs, err)
	} else if cfg.BcryptCost < bcrypt.MinCost || cfg.BcryptCost > bcrypt.MaxCost {
		errs = append(errs, fmt.Errorf("BCRYPT_COST must be between %d and %d", bcrypt.MinCost, bcrypt.MaxCost))
	}
	if err := cfg.LogLevel.UnmarshalText([]byte(getEnv("LOG_LEVEL", "info"))); err != nil {
		errs = append(errs, fmt.Errorf("LOG_LEVEL: %w", err))
	}
	if v := os.Getenv("SHUTDOWN_TIMEOUT"); v != "" {
		if cfg.ShutdownTimeout, err = time.ParseDuration(v); err != nil {
			errs = append(errs, fmt.Errorf("SHUTDOWN_TIMEOUT: %w", err))
		}
	}
	if cfg.LoginIPFailures, err = getInt("IAM_LOGIN_IP_FAILURES", 20); err != nil {
		errs = append(errs, err)
	} else if cfg.LoginIPFailures < 0 {
		errs = append(errs, errors.New("IAM_LOGIN_IP_FAILURES must be 0 (off) or more"))
	}
	cfg.LoginIPWindow = 10 * time.Minute
	if v := os.Getenv("IAM_LOGIN_IP_WINDOW"); v != "" {
		if cfg.LoginIPWindow, err = time.ParseDuration(v); err != nil {
			errs = append(errs, fmt.Errorf("IAM_LOGIN_IP_WINDOW: %w", err))
		} else if cfg.LoginIPWindow < time.Minute || cfg.LoginIPWindow > 24*time.Hour {
			errs = append(errs, errors.New("IAM_LOGIN_IP_WINDOW must be between 1m and 24h"))
		}
	}

	return cfg, errors.Join(errs...)
}

func getEnv(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

func getInt(key string, def int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return n, nil
}

func splitList(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ClientOperations are the operations an internal caller can be granted in
// LEDGER_CLIENTS (TRD §6.1).
var ClientOperations = []string{"account_open", "credit", "debit", "void", "freeze", "unfreeze", "read"}

// ClientCredential is one internal caller of ledger-api: its id, the hex
// SHA-256 of its bearer token, and the operations it may perform.
type ClientCredential struct {
	ID         string
	TokenHash  string
	Operations []string
}

// LedgerConfig is the configuration of cmd/ledger-api.
type LedgerConfig struct {
	ServiceName      string
	HTTPAddr         string
	DatabaseURL      string
	RedisAddr        string // iam-api's session store, for the user routes
	RedisUsername    string // REDIS_USERNAME: this service's Redis ACL user (docker-compose.yml)
	RedisPassword    string
	RedisDB          int
	LogLevel         slog.Level
	TrustedProxies   []string
	ShutdownTimeout  time.Duration
	Clients          []ClientCredential
	OverdraftClients []string
	UnfreezeClients  []string // the only clients LEDGER_CLIENTS may grant unfreeze (TRD §16 Q6)
	Currencies       []string
	MaxAmount        int64
	ProcessTimeout   time.Duration
	IdempotencyTTL   time.Duration
	EventsTopic      string
	MaxInFlight      int           // LEDGER_MAX_IN_FLIGHT: API requests handled at once; 0 turns the cap off (#280)
	AdmitWait        time.Duration // LEDGER_ADMIT_WAIT: how long a request over the cap waits for a slot before 503
}

// LoadLedger reads the ledger-api environment (TRD §12.2).
func LoadLedger() (LedgerConfig, error) {
	var errs []error
	cfg := LedgerConfig{
		ServiceName:      getEnv("SERVICE_NAME", "ledger-api"),
		HTTPAddr:         getEnv("LEDGER_HTTP_ADDR", ":8081"),
		DatabaseURL:      os.Getenv("DATABASE_URL"),
		RedisAddr:        getEnv("REDIS_ADDR", "localhost:6379"),
		RedisUsername:    os.Getenv("REDIS_USERNAME"),
		RedisPassword:    os.Getenv("REDIS_PASSWORD"),
		TrustedProxies:   splitList(os.Getenv("TRUSTED_PROXIES")),
		OverdraftClients: splitList(os.Getenv("LEDGER_OVERDRAFT_CLIENTS")),
		UnfreezeClients:  splitList(getEnv("LEDGER_UNFREEZE_CLIENTS", "ops")),
		Currencies:       splitList(getEnv("LEDGER_CURRENCIES", "IDR")),
		EventsTopic:      getEnv("KAFKA_TOPIC_EVENTS", "ledger.events.v1"),
	}
	if cfg.DatabaseURL == "" {
		errs = append(errs, errors.New("DATABASE_URL is required"))
	}
	if err := cfg.LogLevel.UnmarshalText([]byte(getEnv("LOG_LEVEL", "info"))); err != nil {
		errs = append(errs, fmt.Errorf("LOG_LEVEL: %w", err))
	}
	var err error
	if cfg.RedisDB, err = getInt("REDIS_DB", 0); err != nil {
		errs = append(errs, err)
	}
	if cfg.ShutdownTimeout, err = getDuration("SHUTDOWN_TIMEOUT", 15*time.Second); err != nil {
		errs = append(errs, err)
	}
	if cfg.ProcessTimeout, err = getDuration("LEDGER_PROCESS_TIMEOUT", 2*time.Second); err != nil {
		errs = append(errs, err)
	}
	if cfg.IdempotencyTTL, err = getDuration("IDEMPOTENCY_TTL", 24*time.Hour); err != nil {
		errs = append(errs, err)
	}
	if cfg.MaxInFlight, err = getInt("LEDGER_MAX_IN_FLIGHT", 64); err != nil {
		errs = append(errs, err)
	} else if cfg.MaxInFlight < 0 {
		errs = append(errs, errors.New("LEDGER_MAX_IN_FLIGHT must be 0 (off) or more"))
	}
	if cfg.AdmitWait, err = getDuration("LEDGER_ADMIT_WAIT", 250*time.Millisecond); err != nil {
		errs = append(errs, err)
	} else if cfg.AdmitWait < 0 {
		errs = append(errs, errors.New("LEDGER_ADMIT_WAIT must not be negative"))
	}
	if v := getEnv("LEDGER_MAX_AMOUNT", "1000000000000"); v != "" {
		if cfg.MaxAmount, err = strconv.ParseInt(v, 10, 64); err != nil {
			errs = append(errs, fmt.Errorf("LEDGER_MAX_AMOUNT: %w", err))
		}
	}
	if cfg.Clients, err = ParseClients(os.Getenv("LEDGER_CLIENTS")); err != nil {
		errs = append(errs, err)
	} else if err := CheckUnfreezeGrants(cfg.Clients, cfg.UnfreezeClients); err != nil {
		errs = append(errs, err)
	}
	return cfg, errors.Join(errs...)
}

// WorkerConfig is the configuration of cmd/ledger-worker.
type WorkerConfig struct {
	ServiceName     string
	HTTPAddr        string // /healthz and /readyz only
	DatabaseURL     string
	LogLevel        slog.Level
	ShutdownTimeout time.Duration
	Currencies      []string
	MaxAmount       int64
	ProcessTimeout  time.Duration
	IdempotencyTTL  time.Duration
	EventsTopic     string
	SweepInterval   time.Duration // LEDGER_SWEEP_INTERVAL
	SweepAfter      time.Duration // LEDGER_SWEEP_AFTER
	PendingMaxAge   time.Duration // LEDGER_PENDING_MAX_AGE
	PurgeInterval   time.Duration // IDEMPOTENCY_PURGE_INTERVAL
	KafkaBrokers    []string      // KAFKA_BROKERS
	OutboxPoll      time.Duration // OUTBOX_POLL_INTERVAL
	OutboxBatch     int           // OUTBOX_BATCH_SIZE
	OutboxRetention time.Duration // OUTBOX_RETENTION
	OutboxPublish   time.Duration // OUTBOX_PUBLISH_TIMEOUT: bound on one batch
	ReconcileEvery  time.Duration // RECONCILE_INTERVAL
	Archive         ArchiveConfig
}

// ArchiveConfig is the archiver's part of the ledger-worker config (TRD §7.8).
// The archiver is off while BucketURI is empty.
type ArchiveConfig struct {
	After         time.Duration // LEDGER_ARCHIVE_AFTER
	BucketURI     string        // ARCHIVE_BUCKET_URI, s3://bucket[/prefix]
	HoldAll       bool          // LEDGER_LEGAL_HOLD=*
	Hold          []string      // LEDGER_LEGAL_HOLD account ids
	Endpoint      string        // ARCHIVE_S3_ENDPOINT, host:port
	AccessKey     string        // ARCHIVE_S3_ACCESS_KEY; empty with SecretKey: the pod's cloud identity
	SecretKey     string        // ARCHIVE_S3_SECRET_KEY
	Region        string        // ARCHIVE_S3_REGION
	Secure        bool          // ARCHIVE_S3_SECURE (https)
	RetentionDays uint          // ARCHIVE_RETENTION_DAYS, used only when the worker creates the bucket
	CreateBucket  bool          // ARCHIVE_CREATE_BUCKET (local stacks)
}

// LoadWorker reads the ledger-worker environment (TRD §12.2).
func LoadWorker() (WorkerConfig, error) {
	var errs []error
	cfg := WorkerConfig{
		ServiceName:  getEnv("SERVICE_NAME", "ledger-worker"),
		HTTPAddr:     getEnv("WORKER_HTTP_ADDR", ":8082"),
		DatabaseURL:  os.Getenv("DATABASE_URL"),
		Currencies:   splitList(getEnv("LEDGER_CURRENCIES", "IDR")),
		EventsTopic:  getEnv("KAFKA_TOPIC_EVENTS", "ledger.events.v1"),
		KafkaBrokers: splitList(getEnv("KAFKA_BROKERS", "localhost:9094")),
	}
	if cfg.DatabaseURL == "" {
		errs = append(errs, errors.New("DATABASE_URL is required"))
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
		{&cfg.ShutdownTimeout, "SHUTDOWN_TIMEOUT", 15 * time.Second},
		{&cfg.ProcessTimeout, "LEDGER_PROCESS_TIMEOUT", 2 * time.Second},
		{&cfg.IdempotencyTTL, "IDEMPOTENCY_TTL", 24 * time.Hour},
		{&cfg.SweepInterval, "LEDGER_SWEEP_INTERVAL", 5 * time.Second},
		{&cfg.SweepAfter, "LEDGER_SWEEP_AFTER", 5 * time.Second},
		{&cfg.PendingMaxAge, "LEDGER_PENDING_MAX_AGE", 15 * time.Minute},
		{&cfg.PurgeInterval, "IDEMPOTENCY_PURGE_INTERVAL", time.Minute},
		{&cfg.OutboxPoll, "OUTBOX_POLL_INTERVAL", 200 * time.Millisecond},
		{&cfg.OutboxRetention, "OUTBOX_RETENTION", 72 * time.Hour},
		{&cfg.OutboxPublish, "OUTBOX_PUBLISH_TIMEOUT", 10 * time.Second},
		{&cfg.ReconcileEvery, "RECONCILE_INTERVAL", time.Minute},
		{&cfg.Archive.After, "LEDGER_ARCHIVE_AFTER", 61320 * time.Hour}, // 7 years
	} {
		if *d.dst, err = getDuration(d.key, d.def); err != nil {
			errs = append(errs, err)
		}
	}
	if cfg.SweepInterval <= 0 || cfg.PurgeInterval <= 0 || cfg.OutboxPoll <= 0 || cfg.OutboxRetention <= 0 || cfg.OutboxPublish <= 0 || cfg.ReconcileEvery <= 0 {
		errs = append(errs, errors.New("LEDGER_SWEEP_INTERVAL, IDEMPOTENCY_PURGE_INTERVAL, OUTBOX_POLL_INTERVAL, OUTBOX_RETENTION, OUTBOX_PUBLISH_TIMEOUT and RECONCILE_INTERVAL must be positive"))
	}
	if len(cfg.KafkaBrokers) == 0 {
		errs = append(errs, errors.New("KAFKA_BROKERS is required"))
	}
	if a, err := loadArchive(cfg.Archive.After); err != nil {
		errs = append(errs, err)
	} else {
		cfg.Archive = a
	}
	// A sweep must not race the request path's own Tx2.
	if cfg.SweepAfter < cfg.ProcessTimeout {
		errs = append(errs, errors.New("LEDGER_SWEEP_AFTER must be at least LEDGER_PROCESS_TIMEOUT"))
	}
	if v := getEnv("LEDGER_MAX_AMOUNT", "1000000000000"); v != "" {
		if cfg.MaxAmount, err = strconv.ParseInt(v, 10, 64); err != nil {
			errs = append(errs, fmt.Errorf("LEDGER_MAX_AMOUNT: %w", err))
		}
	}
	return cfg, errors.Join(errs...)
}

// FraudConfig is the configuration of cmd/fraud-engine (TRD §12.2).
type FraudConfig struct {
	ServiceName     string
	HTTPAddr        string // /healthz and /readyz only
	LogLevel        slog.Level
	ShutdownTimeout time.Duration
	KafkaBrokers    []string
	EventsTopic     string
	Group           string
	RedisAddr       string
	RedisUsername   string // REDIS_USERNAME: this service's Redis ACL user (docker-compose.yml)
	RedisPassword   string
	RedisDB         int
	LedgerAPIURL    string
	ClientToken     string // FRAUD_CLIENT_TOKEN: this engine's ledger-api service token; never logged
	FreezeRetry     time.Duration
	TopupMax        int
	TopupWindow     time.Duration
	DebitWindow     time.Duration
	DebitMaxCount   int
	DebitLimits     map[string]int64
	PayoutClients   []string
	PayoutWindow    time.Duration
	PayoutMaxCount  int
	PayoutLimits    map[string]int64
}

// LoadFraud reads the fraud-engine environment. The thresholds are TRD §16
// Q7; their production values are tracked in the P4 issue.
func LoadFraud() (FraudConfig, error) {
	var errs []error
	cfg := FraudConfig{
		ServiceName:   getEnv("SERVICE_NAME", "fraud-engine"),
		HTTPAddr:      getEnv("FRAUD_HTTP_ADDR", ":8083"),
		KafkaBrokers:  splitList(getEnv("KAFKA_BROKERS", "localhost:9094")),
		EventsTopic:   getEnv("KAFKA_TOPIC_EVENTS", "ledger.events.v1"),
		Group:         getEnv("FRAUD_CONSUMER_GROUP", "fraud-engine"),
		RedisAddr:     getEnv("REDIS_ADDR", "localhost:6379"),
		RedisUsername: os.Getenv("REDIS_USERNAME"),
		RedisPassword: os.Getenv("REDIS_PASSWORD"),
		LedgerAPIURL:  getEnv("LEDGER_API_URL", "http://localhost:8081"),
		ClientToken:   os.Getenv("FRAUD_CLIENT_TOKEN"),
	}
	if err := cfg.LogLevel.UnmarshalText([]byte(getEnv("LOG_LEVEL", "info"))); err != nil {
		errs = append(errs, fmt.Errorf("LOG_LEVEL: %w", err))
	}
	if cfg.ClientToken == "" {
		errs = append(errs, errors.New("FRAUD_CLIENT_TOKEN is required"))
	}
	if len(cfg.KafkaBrokers) == 0 {
		errs = append(errs, errors.New("KAFKA_BROKERS is required"))
	}
	var err error
	for _, n := range []struct {
		dst      *int
		key      string
		def, low int
	}{
		{&cfg.RedisDB, "REDIS_DB", 0, 0},
		{&cfg.TopupMax, "FRAUD_TOPUP_MAX", 3, 1},
		{&cfg.DebitMaxCount, "FRAUD_DEBIT_MAX_COUNT", 30, 1},
		{&cfg.PayoutMaxCount, "FRAUD_PAYOUT_MAX_COUNT", 10, 1},
	} {
		if *n.dst, err = getInt(n.key, n.def); err != nil {
			errs = append(errs, err)
		} else if *n.dst < n.low {
			errs = append(errs, fmt.Errorf("%s must be at least %d", n.key, n.low))
		}
	}
	for _, d := range []struct {
		dst *time.Duration
		key string
		def time.Duration
	}{
		{&cfg.ShutdownTimeout, "SHUTDOWN_TIMEOUT", 15 * time.Second},
		{&cfg.FreezeRetry, "FRAUD_FREEZE_RETRY", 30 * time.Second},
		{&cfg.TopupWindow, "FRAUD_TOPUP_WINDOW", 5 * time.Minute},
		{&cfg.DebitWindow, "FRAUD_DEBIT_WINDOW", time.Hour},
		{&cfg.PayoutWindow, "FRAUD_PAYOUT_WINDOW", time.Hour},
	} {
		if *d.dst, err = getDuration(d.key, d.def); err != nil {
			errs = append(errs, err)
		} else if *d.dst <= 0 {
			errs = append(errs, fmt.Errorf("%s must be positive", d.key))
		}
	}
	if cfg.DebitLimits, err = parseCurrencyLimits("FRAUD_DEBIT_LIMITS", getEnv("FRAUD_DEBIT_LIMITS", "IDR:50000000")); err != nil {
		errs = append(errs, err)
	}
	// #109: debits by these ledger clients are payouts, judged by
	// payout_volume instead of debit_volume. Empty: payouts are plain debits.
	cfg.PayoutClients = splitList(getEnv("FRAUD_PAYOUT_CLIENTS", "payout"))
	if cfg.PayoutLimits, err = parseCurrencyLimits("FRAUD_PAYOUT_LIMITS", getEnv("FRAUD_PAYOUT_LIMITS", "IDR:500000000")); err != nil {
		errs = append(errs, err)
	}
	return cfg, errors.Join(errs...)
}

// ParseCurrencyLimits parses FRAUD_DEBIT_LIMITS: "IDR:50000000,USD:5000",
// amounts in minor units. A currency may appear once; empty means no limits.
func ParseCurrencyLimits(v string) (map[string]int64, error) {
	return parseCurrencyLimits("FRAUD_DEBIT_LIMITS", v)
}

// parseCurrencyLimits is ParseCurrencyLimits for the variable called name
// (FRAUD_DEBIT_LIMITS or FRAUD_PAYOUT_LIMITS), which its errors name.
func parseCurrencyLimits(name, v string) (map[string]int64, error) {
	out := map[string]int64{}
	for _, entry := range splitList(v) {
		cur, amount, ok := strings.Cut(entry, ":")
		cur = strings.TrimSpace(cur)
		n, err := strconv.ParseInt(strings.TrimSpace(amount), 10, 64)
		switch {
		case !ok || !currencyPattern.MatchString(cur):
			return nil, fmt.Errorf("%s: %q must be CUR:amount with an ISO 4217 code", name, entry)
		case err != nil || n <= 0:
			return nil, fmt.Errorf("%s: %s limit must be a positive integer (minor units)", name, cur)
		case out[cur] != 0:
			return nil, fmt.Errorf("%s: %s appears twice", name, cur)
		}
		out[cur] = n
	}
	return out, nil
}

// ParseClients parses LEDGER_CLIENTS: "id:sha256hex:op,op;id2:...". It
// rejects unknown operations, malformed hashes, and duplicate ids or hashes.
// The error never contains the hash values.
func ParseClients(v string) ([]ClientCredential, error) {
	if strings.TrimSpace(v) == "" {
		return nil, errors.New("LEDGER_CLIENTS is required")
	}
	var out []ClientCredential
	ids, hashes := map[string]bool{}, map[string]bool{}
	for i, entry := range strings.Split(v, ";") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		parts := strings.Split(entry, ":")
		if len(parts) != 3 {
			return nil, fmt.Errorf("LEDGER_CLIENTS entry %d: want id:sha256hex:ops", i+1)
		}
		c := ClientCredential{ID: strings.TrimSpace(parts[0]), TokenHash: strings.ToLower(strings.TrimSpace(parts[1])), Operations: splitList(parts[2])}
		switch {
		case !clientIDPattern.MatchString(c.ID):
			return nil, fmt.Errorf("LEDGER_CLIENTS entry %d: client id must match %s", i+1, clientIDPattern)
		case !sha256Pattern.MatchString(c.TokenHash):
			return nil, fmt.Errorf("LEDGER_CLIENTS entry %d (%s): token hash must be 64 hex characters", i+1, c.ID)
		case ids[c.ID]:
			return nil, fmt.Errorf("LEDGER_CLIENTS: duplicate client id %s", c.ID)
		case hashes[c.TokenHash]:
			return nil, fmt.Errorf("LEDGER_CLIENTS entry %d (%s): token hash already used by another client", i+1, c.ID)
		case len(c.Operations) == 0:
			return nil, fmt.Errorf("LEDGER_CLIENTS entry %d (%s): no operations", i+1, c.ID)
		}
		for _, op := range c.Operations {
			if !slices.Contains(ClientOperations, op) {
				return nil, fmt.Errorf("LEDGER_CLIENTS entry %d (%s): unknown operation %q", i+1, c.ID, op)
			}
		}
		ids[c.ID], hashes[c.TokenHash] = true, true
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil, errors.New("LEDGER_CLIENTS is required")
	}
	return out, nil
}

// CheckUnfreezeGrants rejects a LEDGER_CLIENTS that grants unfreeze to a
// client outside allowed, so lifting a freeze stays with operations staff.
func CheckUnfreezeGrants(clients []ClientCredential, allowed []string) error {
	for _, c := range clients {
		if slices.Contains(c.Operations, "unfreeze") && !slices.Contains(allowed, c.ID) {
			return fmt.Errorf("LEDGER_CLIENTS: %s may not be granted unfreeze; LEDGER_UNFREEZE_CLIENTS allows %v", c.ID, allowed)
		}
	}
	return nil
}

var (
	clientIDPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	sha256Pattern   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	currencyPattern = regexp.MustCompile(`^[A-Z]{3}$`)
)

func getDuration(key string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return d, nil
}

func loadArchive(after time.Duration) (ArchiveConfig, error) {
	a := ArchiveConfig{After: after, BucketURI: os.Getenv("ARCHIVE_BUCKET_URI"), Endpoint: os.Getenv("ARCHIVE_S3_ENDPOINT"),
		AccessKey: os.Getenv("ARCHIVE_S3_ACCESS_KEY"), SecretKey: os.Getenv("ARCHIVE_S3_SECRET_KEY"),
		Region: getEnv("ARCHIVE_S3_REGION", "us-east-1")}
	var errs []error
	if after <= 0 {
		errs = append(errs, errors.New("LEDGER_ARCHIVE_AFTER must be positive"))
	}
	switch hold := strings.TrimSpace(os.Getenv("LEDGER_LEGAL_HOLD")); hold {
	case "":
	case "*":
		a.HoldAll = true
	default:
		for _, id := range splitList(hold) {
			if !uuidPattern.MatchString(id) {
				errs = append(errs, fmt.Errorf("LEDGER_LEGAL_HOLD: %q is not an account id (or use *)", id))
				continue
			}
			a.Hold = append(a.Hold, strings.ToLower(id))
		}
	}
	for _, b := range []struct {
		dst *bool
		key string
		def bool
	}{{&a.Secure, "ARCHIVE_S3_SECURE", true}, {&a.CreateBucket, "ARCHIVE_CREATE_BUCKET", false}} {
		v, err := strconv.ParseBool(getEnv(b.key, strconv.FormatBool(b.def)))
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", b.key, err))
		}
		*b.dst = v
	}
	days, err := getInt("ARCHIVE_RETENTION_DAYS", 36500)
	if err != nil || days < 1 {
		errs = append(errs, errors.New("ARCHIVE_RETENTION_DAYS must be a positive number of days"))
	}
	a.RetentionDays = uint(max(days, 0))
	if a.BucketURI != "" {
		if a.Endpoint == "" {
			errs = append(errs, errors.New("ARCHIVE_BUCKET_URI needs ARCHIVE_S3_ENDPOINT"))
		}
		switch {
		case (a.AccessKey == "") != (a.SecretKey == ""):
			errs = append(errs, errors.New("ARCHIVE_S3_ACCESS_KEY and ARCHIVE_S3_SECRET_KEY go together: set both, or neither for the pod's cloud identity"))
		case a.AccessKey == "" && !podIdentity():
			errs = append(errs, errors.New("ARCHIVE_BUCKET_URI needs ARCHIVE_S3_ACCESS_KEY and ARCHIVE_S3_SECRET_KEY, or a pod with a cloud identity (EKS Pod Identity)"))
		}
	}
	return a, errors.Join(errs...)
}

// podIdentity reports whether this pod has an EKS Pod Identity: EKS sets both
// variables on a pod whose ServiceAccount has a role. Without this check a
// forgotten access key would send the S3 client to the node's metadata
// server, and it would archive as the node's role.
func podIdentity() bool {
	return os.Getenv("AWS_CONTAINER_CREDENTIALS_FULL_URI") != "" && os.Getenv("AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE") != ""
}

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// ConsoleConfig is ledger-console's environment (spec/2026-11-10 Web
// Console Design D§4). Upstream URLs and service tokens are added with the
// routes that use them (C2.2, C2.3).
type ConsoleConfig struct {
	ServiceName     string
	HTTPAddr        string // CONSOLE_HTTP_ADDR
	WebDir          string // CONSOLE_WEB_DIR: the built app (index.html, assets/)
	AuthAPIURL      string // CONSOLE_AUTH_API_URL: iam-api (formerly auth-api), for the auth pages
	LedgerAPIURL    string // CONSOLE_LEDGER_API_URL: ledger-api, for My account
	DemoActions     bool   // CONSOLE_DEMO_ACTIONS: open, credit and debit on My account
	OnboardingToken string // CONSOLE_ONBOARDING_TOKEN: opens accounts; never logged
	PaymentsToken   string // CONSOLE_PAYMENTS_TOKEN: demo credits and debits; never logged
	ReadToken       string // CONSOLE_READ_TOKEN: ledger-api's read operation, for the ops screens; never logged
	ProxyToken      string // CONSOLE_PROXY_TOKEN: shared with auth-api, vouches for the client address it sends; never logged
	RedisAddr       string // REDIS_ADDR: iam-api's sessions and access sets, read by the guard
	RedisUsername   string // REDIS_USERNAME: this service's Redis ACL user (docker-compose.yml)
	RedisPassword   string // REDIS_PASSWORD; never logged
	RedisDB         int    // REDIS_DB
	LokiURL         string // CONSOLE_LOKI_URL: the activity signals; "" leaves them out
	GrafanaURL      string // CONSOLE_GRAFANA_URL: Grafana as the browser reaches it, for Explore links; "" leaves them out
	// AllowedHosts (CONSOLE_ALLOWED_HOSTS) are the Host headers the console
	// answers: its own address by default, nil for any ("*").
	AllowedHosts    []string
	LogLevel        slog.Level
	TrustedProxies  []string
	ShutdownTimeout time.Duration
}

func LoadConsole() (ConsoleConfig, error) {
	var errs []error
	cfg := ConsoleConfig{
		ServiceName:     getEnv("SERVICE_NAME", "ledger-console"),
		HTTPAddr:        getEnv("CONSOLE_HTTP_ADDR", ":8090"),
		WebDir:          getEnv("CONSOLE_WEB_DIR", "/web"),
		AuthAPIURL:      getEnv("CONSOLE_AUTH_API_URL", "http://localhost:8080"),
		LedgerAPIURL:    getEnv("CONSOLE_LEDGER_API_URL", "http://localhost:8081"),
		OnboardingToken: os.Getenv("CONSOLE_ONBOARDING_TOKEN"),
		PaymentsToken:   os.Getenv("CONSOLE_PAYMENTS_TOKEN"),
		ReadToken:       os.Getenv("CONSOLE_READ_TOKEN"),
		ProxyToken:      os.Getenv("CONSOLE_PROXY_TOKEN"),
		RedisAddr:       getEnv("REDIS_ADDR", "localhost:6379"),
		RedisUsername:   os.Getenv("REDIS_USERNAME"),
		RedisPassword:   os.Getenv("REDIS_PASSWORD"),
		LokiURL:         os.Getenv("CONSOLE_LOKI_URL"),
		GrafanaURL:      strings.TrimRight(os.Getenv("CONSOLE_GRAFANA_URL"), "/"),
		AllowedHosts:    splitList(getEnv("CONSOLE_ALLOWED_HOSTS", "localhost:8090,127.0.0.1:8090")),
		TrustedProxies:  splitList(os.Getenv("TRUSTED_PROXIES")),
		ShutdownTimeout: 15 * time.Second,
	}
	if err := cfg.LogLevel.UnmarshalText([]byte(getEnv("LOG_LEVEL", "info"))); err != nil {
		errs = append(errs, fmt.Errorf("LOG_LEVEL: %w", err))
	}
	if v := os.Getenv("SHUTDOWN_TIMEOUT"); v != "" {
		var err error
		if cfg.ShutdownTimeout, err = time.ParseDuration(v); err != nil {
			errs = append(errs, fmt.Errorf("SHUTDOWN_TIMEOUT: %w", err))
		}
	}
	if db, err := getInt("REDIS_DB", 0); err != nil {
		errs = append(errs, err)
	} else {
		cfg.RedisDB = db
	}
	if len(cfg.AllowedHosts) == 1 && cfg.AllowedHosts[0] == "*" {
		cfg.AllowedHosts = nil
	}
	urls := map[string]string{"CONSOLE_AUTH_API_URL": cfg.AuthAPIURL, "CONSOLE_LEDGER_API_URL": cfg.LedgerAPIURL}
	if cfg.LokiURL != "" {
		urls["CONSOLE_LOKI_URL"] = cfg.LokiURL
	}
	if cfg.GrafanaURL != "" {
		urls["CONSOLE_GRAFANA_URL"] = cfg.GrafanaURL
	}
	for key, v := range urls {
		if u, err := url.Parse(v); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			errs = append(errs, fmt.Errorf("%s must be an http(s) URL, not %q", key, v))
		}
	}
	switch v := getEnv("CONSOLE_DEMO_ACTIONS", "false"); v {
	case "true", "false":
		cfg.DemoActions = v == "true"
	default:
		errs = append(errs, fmt.Errorf("CONSOLE_DEMO_ACTIONS must be true or false, not %q", v))
	}
	if cfg.DemoActions && (cfg.OnboardingToken == "" || cfg.PaymentsToken == "") {
		errs = append(errs, errors.New("CONSOLE_DEMO_ACTIONS=true needs CONSOLE_ONBOARDING_TOKEN and CONSOLE_PAYMENTS_TOKEN"))
	}
	return cfg, errors.Join(errs...)
}

// MoneyOutConfig is money-out-middleware's configuration (spec/money-out
// TRD §4). It has its own database (MOM_DATABASE_URL), never the core's.
type MoneyOutConfig struct {
	ServiceName     string
	HTTPAddr        string           // MOM_HTTP_ADDR: the read-only ops API, /healthz and /readyz
	DatabaseURL     string           // MOM_DATABASE_URL (required)
	Clients         []MoneyOutClient // MOM_CLIENTS (required): who may call the ops API
	LogLevel        slog.Level
	ShutdownTimeout time.Duration
	TrustedProxies  []string
	KafkaBrokers    []string
	Group           string        // MOM_CONSUMER_GROUP
	OutboxPoll      time.Duration // OUTBOX_POLL_INTERVAL
	OutboxBatch     int           // OUTBOX_BATCH_SIZE
	OutboxRetention time.Duration // OUTBOX_RETENTION
	OutboxPublish   time.Duration // OUTBOX_PUBLISH_TIMEOUT
	RoutingFile     string        // MOM_ROUTING_FILE: config/money-out/routing.yaml (P§3.1)
	RoutingReload   time.Duration // MOM_ROUTING_RELOAD: how often the file is checked for a change
	RoutingMode     string        // MOM_ROUTING_MODE: v1 (default) | shadow | active: which engine acts (orchestrator O2.3, T§8.5)
	HealthInterval  time.Duration // MOM_HEALTH_INTERVAL: the route_stats job, and every instance's health snapshot refresh (O1.3)
	HealthWindow    time.Duration // MOM_HEALTH_WINDOW: the recent period route health is judged over (at least 1m: route_stats is per minute)
	PolicyReload    time.Duration // MOM_POLICY_RELOAD: every instance rereads the client policies this often, and on each NOTIFY policy_changed (O4.1)
	PolicyMaxDays   int           // MOM_POLICY_MAX_DAYS: a policy's valid_until is at most this many days away (T§7.1)
	DeferRecheck    time.Duration // MOM_DEFER_RECHECK: a deferred transfer looks for a route again at least this often (O4.3)
	DispatchWait    time.Duration // MOM_DISPATCH_WAIT: how long a dispatcher or inquiries run waits for its calls; the rest finish in the background (O5.3)
	PoolPatience    time.Duration // MOM_POOL_PATIENCE: how long after it is received a transfer waits for its best route's full pool before taking the next route with room (active mode, O6.2)

	// Dispatch (M4.2): on when BankMiddlewares is set.
	BankMiddlewares map[string]string // MOM_BANK_MIDDLEWARES: name=base URL, comma separated
	SigningKey      string            // MOM_SIGNING_KEY or MOM_SIGNING_KEY_FILE: the Ed25519 seed, base64
	SigningKID      string            // MOM_SIGNING_KID: the kid the bank middlewares know it by
	BMWTimeout      time.Duration     // MOM_BMW_TIMEOUT: one call to a bank middleware
	InquiryInterval time.Duration     // MOM_INQUIRY_INTERVAL
	InquiryFor      time.Duration     // MOM_INQUIRY_FOR: then NEEDS_MANUAL_REVIEW
	StaleDispatch   time.Duration     // MOM_STALE_DISPATCH: a DISPATCHING attempt this old is inquired
	RetryBase       time.Duration     // MOM_RETRY_BASE: same-node retry backoff
	RetryMax        time.Duration     // MOM_RETRY_MAX
	BankEventsGroup string            // MOM_BANK_EVENTS_GROUP: consumer group on money-out.bank-events.v1
	CoreAcksGroup   string            // MOM_CORE_ACKS_GROUP: consumer group on money-out.core-acks.v1 (M5.2)

	// Reconciliation (M6.1, TRD §8).
	ReconAt            time.Duration  // MOM_RECON_AT (HH:MM, WIB): when the daily run of D−1 starts
	ReconStaleAfter    time.Duration  // MOM_RECON_STALE_AFTER: check 4
	ReconAckAfter      time.Duration  // MOM_RECON_ACK_AFTER: a terminal transfer's ack is due by then
	ReconJournalSettle time.Duration  // MOM_RECON_JOURNAL_SETTLE: a row changed more recently isn't compared with the journal
	LedgerURL          string         // MOM_LEDGER_URL: ledger-api, for check 2 ("" skips the core comparison)
	LedgerToken        string         // MOM_LEDGER_TOKEN or MOM_LEDGER_TOKEN_FILE: client money-out (read)
	LedgerTimeout      time.Duration  // MOM_LEDGER_TIMEOUT
	Breaker            breaker.Config // MOM_BREAKER_*: the circuit breakers (M4.3)
}

// parseEndpoints reads "name=url,name=url".
func parseEndpoints(s string) (map[string]string, error) {
	out := map[string]string{}
	for _, item := range splitList(s) {
		name, url, ok := strings.Cut(item, "=")
		name, url = strings.TrimSpace(name), strings.TrimSpace(url)
		if !ok || name == "" || !(strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://")) {
			return nil, fmt.Errorf("MOM_BANK_MIDDLEWARES: %q is not name=http(s)://host", item)
		}
		if _, dup := out[name]; dup {
			return nil, fmt.Errorf("MOM_BANK_MIDDLEWARES: %s listed twice", name)
		}
		out[name] = strings.TrimRight(url, "/")
	}
	return out, nil
}

func LoadMoneyOut() (MoneyOutConfig, error) {
	var errs []error
	cfg := MoneyOutConfig{
		ServiceName:     getEnv("SERVICE_NAME", "money-out-middleware"),
		HTTPAddr:        getEnv("MOM_HTTP_ADDR", ":8085"),
		DatabaseURL:     os.Getenv("MOM_DATABASE_URL"),
		TrustedProxies:  splitList(os.Getenv("TRUSTED_PROXIES")),
		KafkaBrokers:    splitList(getEnv("KAFKA_BROKERS", "localhost:9094")),
		Group:           getEnv("MOM_CONSUMER_GROUP", "money-out-middleware"),
		ShutdownTimeout: 15 * time.Second,
		RoutingFile:     getEnv("MOM_ROUTING_FILE", "config/money-out/routing.yaml"),
		RoutingMode:     getEnv("MOM_ROUTING_MODE", "v1"),
		SigningKID:      getEnv("MOM_SIGNING_KID", "mom-1"),
		BankEventsGroup: getEnv("MOM_BANK_EVENTS_GROUP", "money-out-middleware-bank-events"),
		CoreAcksGroup:   getEnv("MOM_CORE_ACKS_GROUP", "money-out-middleware-core-acks"),
	}
	if eps, err := parseEndpoints(os.Getenv("MOM_BANK_MIDDLEWARES")); err != nil {
		errs = append(errs, err)
	} else {
		cfg.BankMiddlewares = eps
	}
	cfg.SigningKey = os.Getenv("MOM_SIGNING_KEY")
	if f := os.Getenv("MOM_SIGNING_KEY_FILE"); cfg.SigningKey == "" && f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			errs = append(errs, fmt.Errorf("MOM_SIGNING_KEY_FILE: %w", err))
		}
		cfg.SigningKey = strings.TrimSpace(string(b))
	}
	if len(cfg.BankMiddlewares) > 0 && cfg.SigningKey == "" {
		errs = append(errs, errors.New("MOM_SIGNING_KEY or MOM_SIGNING_KEY_FILE is required with MOM_BANK_MIDDLEWARES"))
	}
	if cfg.DatabaseURL == "" {
		errs = append(errs, errors.New("MOM_DATABASE_URL is required"))
	}
	if clients, err := ParseMoneyOutClients(os.Getenv("MOM_CLIENTS")); err != nil {
		errs = append(errs, err)
	} else {
		cfg.Clients = clients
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
		{&cfg.OutboxPoll, "OUTBOX_POLL_INTERVAL", 200 * time.Millisecond},
		{&cfg.OutboxRetention, "OUTBOX_RETENTION", 72 * time.Hour},
		{&cfg.OutboxPublish, "OUTBOX_PUBLISH_TIMEOUT", 10 * time.Second},
		{&cfg.ShutdownTimeout, "SHUTDOWN_TIMEOUT", 15 * time.Second},
		{&cfg.RoutingReload, "MOM_ROUTING_RELOAD", 5 * time.Second},
		{&cfg.HealthInterval, "MOM_HEALTH_INTERVAL", 10 * time.Second},
		{&cfg.HealthWindow, "MOM_HEALTH_WINDOW", 5 * time.Minute},
		{&cfg.PolicyReload, "MOM_POLICY_RELOAD", 5 * time.Second},
		{&cfg.DeferRecheck, "MOM_DEFER_RECHECK", 30 * time.Second},
		{&cfg.DispatchWait, "MOM_DISPATCH_WAIT", time.Second},
		{&cfg.PoolPatience, "MOM_POOL_PATIENCE", 500 * time.Millisecond},
		{&cfg.BMWTimeout, "MOM_BMW_TIMEOUT", 25 * time.Second},
		{&cfg.InquiryInterval, "MOM_INQUIRY_INTERVAL", 5 * time.Second},
		{&cfg.InquiryFor, "MOM_INQUIRY_FOR", 30 * time.Minute},
		{&cfg.StaleDispatch, "MOM_STALE_DISPATCH", time.Minute},
		{&cfg.RetryBase, "MOM_RETRY_BASE", time.Second},
		{&cfg.RetryMax, "MOM_RETRY_MAX", 30 * time.Second},
	} {
		if *d.dst, err = getDuration(d.key, d.def); err != nil {
			errs = append(errs, err)
		} else if *d.dst <= 0 {
			errs = append(errs, fmt.Errorf("%s must be positive", d.key))
		}
	}
	if !slices.Contains([]string{"v1", "shadow", "active"}, cfg.RoutingMode) {
		errs = append(errs, fmt.Errorf("MOM_ROUTING_MODE must be v1, shadow or active, got %q", cfg.RoutingMode))
	}
	if cfg.HealthWindow > 0 && cfg.HealthWindow < time.Minute {
		errs = append(errs, errors.New("MOM_HEALTH_WINDOW must be at least 1m: route_stats rows are per minute"))
	}
	cfg.Breaker = breaker.Config{Window: time.Minute, Cooldown: 30 * time.Second, ProbeTimeout: cfg.StaleDispatch}
	for _, n := range []struct {
		dst *int
		key string
		def int
	}{
		{&cfg.Breaker.Failures, "MOM_BREAKER_FAILURES", 5},
		{&cfg.Breaker.ErrorRatePercent, "MOM_BREAKER_ERROR_RATE", 50},
		{&cfg.Breaker.MinCalls, "MOM_BREAKER_MIN_CALLS", 10},
		{&cfg.Breaker.Probes, "MOM_BREAKER_PROBES", 1},
		{&cfg.PolicyMaxDays, "MOM_POLICY_MAX_DAYS", 90},
	} {
		if *n.dst, err = getInt(n.key, n.def); err != nil {
			errs = append(errs, err)
		}
	}
	if cfg.PolicyMaxDays < 1 || cfg.PolicyMaxDays > 366 {
		errs = append(errs, errors.New("MOM_POLICY_MAX_DAYS must be 1-366"))
	}
	if cfg.Breaker.Window, err = getDuration("MOM_BREAKER_WINDOW", time.Minute); err != nil {
		errs = append(errs, err)
	}
	if cfg.Breaker.Cooldown, err = getDuration("MOM_BREAKER_COOLDOWN", 30*time.Second); err != nil {
		errs = append(errs, err)
	}
	if err := cfg.Breaker.Validate(); err != nil {
		errs = append(errs, fmt.Errorf("MOM_BREAKER_*: %w", err))
	}
	if cfg.StaleDispatch <= cfg.BMWTimeout {
		errs = append(errs, errors.New("MOM_STALE_DISPATCH must be longer than MOM_BMW_TIMEOUT: a call still in flight isn't stale"))
	}
	if cfg.RetryMax < cfg.RetryBase {
		errs = append(errs, errors.New("MOM_RETRY_MAX must be at least MOM_RETRY_BASE"))
	}
	errs = append(errs, loadRecon(&cfg)...)
	return cfg, errors.Join(errs...)
}

func loadRecon(cfg *MoneyOutConfig) []error {
	var errs []error
	at := getEnv("MOM_RECON_AT", "01:00")
	if t, err := time.Parse("15:04", at); err != nil {
		errs = append(errs, fmt.Errorf("MOM_RECON_AT must be HH:MM (WIB), not %q", at))
	} else {
		cfg.ReconAt = time.Duration(t.Hour())*time.Hour + time.Duration(t.Minute())*time.Minute
	}
	for _, d := range []struct {
		dst *time.Duration
		key string
		def time.Duration
	}{
		{&cfg.ReconStaleAfter, "MOM_RECON_STALE_AFTER", 24 * time.Hour},
		{&cfg.ReconAckAfter, "MOM_RECON_ACK_AFTER", 15 * time.Minute},
		{&cfg.ReconJournalSettle, "MOM_RECON_JOURNAL_SETTLE", time.Minute},
		{&cfg.LedgerTimeout, "MOM_LEDGER_TIMEOUT", 5 * time.Second},
	} {
		var err error
		if *d.dst, err = getDuration(d.key, d.def); err != nil {
			errs = append(errs, err)
		} else if *d.dst <= 0 {
			errs = append(errs, fmt.Errorf("%s must be positive", d.key))
		}
	}
	cfg.LedgerURL = strings.TrimRight(os.Getenv("MOM_LEDGER_URL"), "/")
	cfg.LedgerToken = os.Getenv("MOM_LEDGER_TOKEN")
	if f := os.Getenv("MOM_LEDGER_TOKEN_FILE"); cfg.LedgerToken == "" && f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			errs = append(errs, fmt.Errorf("MOM_LEDGER_TOKEN_FILE: %w", err))
		}
		cfg.LedgerToken = strings.TrimSpace(string(b))
	}
	if cfg.LedgerURL != "" {
		if u, err := url.Parse(cfg.LedgerURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			errs = append(errs, errors.New("MOM_LEDGER_URL must be an http(s) URL"))
		} else if cfg.LedgerToken == "" {
			errs = append(errs, errors.New("MOM_LEDGER_TOKEN or MOM_LEDGER_TOKEN_FILE is required with MOM_LEDGER_URL"))
		}
	}
	return errs
}
