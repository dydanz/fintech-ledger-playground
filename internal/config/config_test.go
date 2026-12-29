package config_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/config"
)

var (
	hashA = strings.Repeat("a", 64)
	hashB = strings.Repeat("b", 64)
)

func TestParseClients(t *testing.T) {
	got, err := config.ParseClients("payments:" + hashA + ":credit,debit,read; ops:" + strings.ToUpper(hashB) + ":freeze;")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "payments" || got[0].TokenHash != hashA || strings.Join(got[0].Operations, ",") != "credit,debit,read" ||
		got[1].ID != "ops" || got[1].TokenHash != hashB {
		t.Fatalf("clients = %+v", got)
	}
}

func TestParseClientsRejects(t *testing.T) {
	for name, v := range map[string]string{
		"empty":          "",
		"only separator": " ; ",
		"missing part":   "payments:" + hashA,
		"short hash":     "payments:abc:credit",
		"bad id":         "Payments:" + hashA + ":credit",
		"unknown op":     "payments:" + hashA + ":teleport",
		"no ops":         "payments:" + hashA + ":",
		"duplicate id":   "p:" + hashA + ":credit;p:" + hashB + ":debit",
		"shared hash":    "p:" + hashA + ":credit;q:" + hashA + ":debit",
	} {
		_, err := config.ParseClients(v)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if strings.Contains(err.Error(), hashA) || strings.Contains(err.Error(), hashB) {
			t.Errorf("%s: error leaks a token hash: %v", name, err)
		}
	}
}

// The auth service is iam-api (spec/2026-12-05 Development Plan - IAM, M1.1):
// its logs carry service="iam-api" unless SERVICE_NAME says otherwise.
func TestLoadIAMDefaults(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ServiceName != "iam-api" || cfg.HTTPAddr != ":8080" {
		t.Fatalf("defaults: service %q, addr %q", cfg.ServiceName, cfg.HTTPAddr)
	}
}

// IAM phase H: the per-address login limit's settings.
func TestLoadIAMLoginIPLimit(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LoginIPFailures != 20 || cfg.LoginIPWindow != 10*time.Minute {
		t.Fatalf("defaults: %d in %v, want 20 in 10m", cfg.LoginIPFailures, cfg.LoginIPWindow)
	}
	t.Setenv("IAM_LOGIN_IP_FAILURES", "0")
	if cfg, err = config.Load(); err != nil || cfg.LoginIPFailures != 0 {
		t.Fatalf("0 (off): %d, %v", cfg.LoginIPFailures, err)
	}
	for name, env := range map[string][2]string{
		"negative":       {"-1", "10m"},
		"not a number":   {"many", "10m"},
		"window too low": {"20", "30s"},
		"window too big": {"20", "25h"},
		"not a duration": {"20", "soon"},
	} {
		t.Setenv("IAM_LOGIN_IP_FAILURES", env[0])
		t.Setenv("IAM_LOGIN_IP_WINDOW", env[1])
		if _, err := config.Load(); err == nil || !strings.Contains(err.Error(), "IAM_LOGIN_IP_") {
			t.Errorf("%s: err %v, want one naming the setting", name, err)
		}
	}
}

func TestLoadLedgerDefaultsAndErrors(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("LEDGER_CLIENTS", "payments:"+hashA+":credit")
	cfg, err := config.LoadLedger()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ServiceName != "ledger-api" || cfg.HTTPAddr != ":8081" || strings.Join(cfg.Currencies, ",") != "IDR" ||
		cfg.MaxAmount != 1_000_000_000_000 || cfg.ProcessTimeout != 2*time.Second || cfg.IdempotencyTTL != 24*time.Hour ||
		cfg.EventsTopic != "ledger.events.v1" || cfg.MaxInFlight != 64 || cfg.AdmitWait != 250*time.Millisecond {
		t.Fatalf("defaults = %+v", cfg)
	}
	t.Setenv("LEDGER_MAX_IN_FLIGHT", "0") // off
	if cfg, err := config.LoadLedger(); err != nil || cfg.MaxInFlight != 0 {
		t.Fatalf("LEDGER_MAX_IN_FLIGHT=0: %+v %v", cfg.MaxInFlight, err)
	}
	t.Setenv("LEDGER_MAX_IN_FLIGHT", "-1")
	t.Setenv("LEDGER_ADMIT_WAIT", "-1s")
	_, err = config.LoadLedger()
	for _, want := range []string{"LEDGER_MAX_IN_FLIGHT", "LEDGER_ADMIT_WAIT"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v does not mention %s", err, want)
		}
	}
	t.Setenv("LEDGER_MAX_IN_FLIGHT", "")
	t.Setenv("LEDGER_ADMIT_WAIT", "")

	t.Setenv("LEDGER_CLIENTS", "")
	t.Setenv("LEDGER_PROCESS_TIMEOUT", "soon")
	t.Setenv("LEDGER_MAX_AMOUNT", "lots")
	_, err = config.LoadLedger()
	for _, want := range []string{"LEDGER_CLIENTS", "LEDGER_PROCESS_TIMEOUT", "LEDGER_MAX_AMOUNT"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v does not mention %s", err, want)
		}
	}
}

// TRD §16 Q6: only LEDGER_UNFREEZE_CLIENTS (default ops) may hold unfreeze.
func TestUnfreezeGrantIsRestricted(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("LEDGER_CLIENTS", "ops:"+hashA+":freeze,unfreeze;fraud-engine:"+hashB+":freeze")
	if _, err := config.LoadLedger(); err != nil {
		t.Fatalf("ops with unfreeze rejected: %v", err)
	}
	t.Setenv("LEDGER_CLIENTS", "ops:"+hashA+":freeze;fraud-engine:"+hashB+":freeze,unfreeze")
	if _, err := config.LoadLedger(); err == nil || !strings.Contains(err.Error(), "fraud-engine may not be granted unfreeze") {
		t.Fatalf("fraud-engine with unfreeze: err = %v", err)
	}
	t.Setenv("LEDGER_UNFREEZE_CLIENTS", "ops,fraud-engine")
	if _, err := config.LoadLedger(); err != nil {
		t.Fatalf("explicitly allowed: %v", err)
	}
}

func TestLoadWorkerDefaultsAndErrors(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	cfg, err := config.LoadWorker()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ServiceName != "ledger-worker" || cfg.HTTPAddr != ":8082" || cfg.SweepInterval != 5*time.Second ||
		cfg.SweepAfter != 5*time.Second || cfg.PendingMaxAge != 15*time.Minute || cfg.PurgeInterval != time.Minute ||
		cfg.ProcessTimeout != 2*time.Second || strings.Join(cfg.Currencies, ",") != "IDR" ||
		cfg.OutboxPoll != 200*time.Millisecond || cfg.OutboxBatch != 500 || cfg.OutboxRetention != 72*time.Hour ||
		strings.Join(cfg.KafkaBrokers, ",") != "localhost:9094" || cfg.ReconcileEvery != time.Minute {
		t.Fatalf("defaults = %+v", cfg)
	}
	t.Setenv("RECONCILE_INTERVAL", "0s")
	if _, err := config.LoadWorker(); err == nil || !strings.Contains(err.Error(), "RECONCILE_INTERVAL") {
		t.Fatalf("zero reconcile interval: %v", err)
	}
	t.Setenv("RECONCILE_INTERVAL", "")
	// The sweeper must not take over a Tx2 the request path may still finish.
	t.Setenv("LEDGER_SWEEP_AFTER", "1s")
	if _, err := config.LoadWorker(); err == nil || !strings.Contains(err.Error(), "LEDGER_SWEEP_AFTER") {
		t.Fatalf("sweep after < process timeout: %v", err)
	}
	t.Setenv("LEDGER_SWEEP_AFTER", "")
	t.Setenv("LEDGER_SWEEP_INTERVAL", "0s")
	if _, err := config.LoadWorker(); err == nil {
		t.Fatal("zero sweep interval accepted")
	}
}

func TestParseCurrencyLimits(t *testing.T) {
	got, err := config.ParseCurrencyLimits(" IDR:50000000 , USD:5000 ")
	if err != nil || got["IDR"] != 50_000_000 || got["USD"] != 5000 || len(got) != 2 {
		t.Fatalf("got %v %v", got, err)
	}
	if got, err := config.ParseCurrencyLimits(""); err != nil || len(got) != 0 {
		t.Fatalf("empty: %v %v", got, err)
	}
	for _, bad := range []string{"IDR", "idr:5", "IDR:0", "IDR:-1", "IDR:1.5", "IDR:5,IDR:6", "IDRX:5"} {
		if _, err := config.ParseCurrencyLimits(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestLoadFraud(t *testing.T) {
	t.Setenv("FRAUD_CLIENT_TOKEN", "tok")
	cfg, err := config.LoadFraud()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ServiceName != "fraud-engine" || cfg.Group != "fraud-engine" || cfg.TopupMax != 3 || cfg.TopupWindow != 5*time.Minute ||
		cfg.DebitWindow != time.Hour || cfg.DebitMaxCount != 30 || cfg.DebitLimits["IDR"] != 50_000_000 || cfg.FreezeRetry != 30*time.Second {
		t.Fatalf("defaults = %+v", cfg)
	}
	// #109: payouts' own rule.
	if len(cfg.PayoutClients) != 1 || cfg.PayoutClients[0] != "payout" || cfg.PayoutWindow != time.Hour || cfg.PayoutMaxCount != 10 ||
		cfg.PayoutLimits["IDR"] != 500_000_000 {
		t.Fatalf("payout defaults = %+v", cfg)
	}
	t.Setenv("FRAUD_CLIENT_TOKEN", "")
	t.Setenv("FRAUD_TOPUP_MAX", "0")
	t.Setenv("FRAUD_DEBIT_LIMITS", "IDR:x")
	t.Setenv("FRAUD_PAYOUT_LIMITS", "IDR:-1")
	t.Setenv("FRAUD_PAYOUT_MAX_COUNT", "0")
	_, err = config.LoadFraud()
	for _, want := range []string{"FRAUD_CLIENT_TOKEN", "FRAUD_TOPUP_MAX", "FRAUD_DEBIT_LIMITS", "FRAUD_PAYOUT_LIMITS", "FRAUD_PAYOUT_MAX_COUNT"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v does not mention %s", err, want)
		}
	}
	if err != nil && strings.Contains(err.Error(), "tok") {
		t.Error("error leaks the token")
	}
}

func TestLoadWorkerArchive(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	cfg, err := config.LoadWorker()
	if err != nil {
		t.Fatal(err)
	}
	if a := cfg.Archive; a.After != 61320*time.Hour || a.BucketURI != "" || a.HoldAll || len(a.Hold) != 0 ||
		!a.Secure || a.CreateBucket || a.RetentionDays != 36500 || a.Region != "us-east-1" {
		t.Fatalf("archive defaults = %+v", a)
	}
	t.Setenv("LEDGER_LEGAL_HOLD", "0192F3C4-0000-7000-8000-000000000001, 0192f3c4-0000-7000-8000-000000000002")
	if cfg, err = config.LoadWorker(); err != nil || len(cfg.Archive.Hold) != 2 || cfg.Archive.Hold[0] != "0192f3c4-0000-7000-8000-000000000001" {
		t.Fatalf("hold list: %+v %v", cfg.Archive.Hold, err)
	}
	t.Setenv("LEDGER_LEGAL_HOLD", "*")
	if cfg, err = config.LoadWorker(); err != nil || !cfg.Archive.HoldAll {
		t.Fatalf("hold all: %+v %v", cfg.Archive, err)
	}
	for key, val := range map[string]string{"LEDGER_LEGAL_HOLD": "alice", "ARCHIVE_BUCKET_URI": "s3://b",
		"ARCHIVE_RETENTION_DAYS": "0", "ARCHIVE_S3_SECURE": "maybe", "LEDGER_ARCHIVE_AFTER": "-1h"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, val)
			if _, err := config.LoadWorker(); err == nil || !strings.Contains(err.Error(), key) && !strings.Contains(err.Error(), "ARCHIVE") {
				t.Fatalf("%s=%s accepted: %v", key, val, err)
			}
		})
	}
}

// The archiver signs in with an access key, or with the pod's cloud identity
// when there is none; half a key, or neither, is refused at startup.
func TestLoadWorkerArchiveCredentials(t *testing.T) {
	const uri, tokenFile = "AWS_CONTAINER_CREDENTIALS_FULL_URI", "AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE"
	const access, secret = "ARCHIVE_S3_ACCESS_KEY", "ARCHIVE_S3_SECRET_KEY"
	for name, tc := range map[string]struct {
		env  map[string]string
		want string // part of the error; empty: accepted
	}{
		"access key":                   {map[string]string{access: "ak", secret: "sk-value"}, ""},
		"pod identity":                 {map[string]string{uri: "http://169.254.170.23/v1/credentials", tokenFile: "/t"}, ""},
		"access key on a pod with one": {map[string]string{access: "ak", secret: "sk-value", uri: "http://169.254.170.23/v1/credentials", tokenFile: "/t"}, ""},
		"neither":                      {nil, "or a pod with a cloud identity"},
		"identity without its token":   {map[string]string{uri: "http://169.254.170.23/v1/credentials"}, "or a pod with a cloud identity"},
		"identity without its address": {map[string]string{tokenFile: "/t"}, "or a pod with a cloud identity"},
		"only the access key":          {map[string]string{access: "ak", uri: "http://169.254.170.23/v1/credentials", tokenFile: "/t"}, "go together"},
		"only the secret key":          {map[string]string{secret: "sk-value", uri: "http://169.254.170.23/v1/credentials", tokenFile: "/t"}, "go together"},
		"no endpoint":                  {map[string]string{access: "ak", secret: "sk-value", "ARCHIVE_S3_ENDPOINT": ""}, "needs ARCHIVE_S3_ENDPOINT"},
	} {
		t.Run(name, func(t *testing.T) {
			for _, k := range []string{uri, tokenFile, access, secret} {
				t.Setenv(k, "")
			}
			t.Setenv("DATABASE_URL", "postgres://x")
			t.Setenv("ARCHIVE_BUCKET_URI", "s3://b")
			t.Setenv("ARCHIVE_S3_ENDPOINT", "s3.example:443")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			cfg, err := config.LoadWorker()
			if tc.want == "" {
				if err != nil || cfg.Archive.AccessKey != tc.env[access] || cfg.Archive.SecretKey != tc.env[secret] {
					t.Fatalf("config = %+v, %v", cfg.Archive, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "sk-value") {
				t.Fatalf("err = %v, want one with %q and no key value", err, tc.want)
			}
		})
	}
}

func TestLoadConsole(t *testing.T) {
	for _, k := range []string{"SERVICE_NAME", "CONSOLE_HTTP_ADDR", "CONSOLE_WEB_DIR", "CONSOLE_AUTH_API_URL", "CONSOLE_LEDGER_API_URL", "CONSOLE_DEMO_ACTIONS", "CONSOLE_ONBOARDING_TOKEN", "CONSOLE_PAYMENTS_TOKEN", "CONSOLE_READ_TOKEN", "CONSOLE_LOKI_URL", "CONSOLE_GRAFANA_URL", "CONSOLE_ALLOWED_HOSTS", "LOG_LEVEL", "SHUTDOWN_TIMEOUT", "TRUSTED_PROXIES"} {
		t.Setenv(k, "")
	}
	cfg, err := config.LoadConsole()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ServiceName != "ledger-console" || cfg.HTTPAddr != ":8090" || cfg.WebDir != "/web" || cfg.AuthAPIURL != "http://localhost:8080" || cfg.LedgerAPIURL != "http://localhost:8081" || cfg.DemoActions || cfg.ShutdownTimeout != 15*time.Second {
		t.Fatalf("defaults = %+v", cfg)
	}
	for key, val := range map[string]string{"LOG_LEVEL": "loud", "SHUTDOWN_TIMEOUT": "soon", "CONSOLE_AUTH_API_URL": "api:8080", "CONSOLE_LEDGER_API_URL": "ftp://x", "CONSOLE_DEMO_ACTIONS": "yes", "CONSOLE_LOKI_URL": "loki:3100", "CONSOLE_GRAFANA_URL": "grafana:3000"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, val)
			if _, err := config.LoadConsole(); err == nil || !strings.Contains(err.Error(), key) {
				t.Fatalf("%s=%s accepted: %v", key, val, err)
			}
		})
	}
	if cfg.GrafanaURL != "" {
		t.Fatalf("GrafanaURL default = %q, want empty (no Explore links)", cfg.GrafanaURL)
	}
	t.Setenv("CONSOLE_GRAFANA_URL", "http://localhost:3000/")
	if cfg, err := config.LoadConsole(); err != nil || cfg.GrafanaURL != "http://localhost:3000" {
		t.Fatalf("CONSOLE_GRAFANA_URL: %q %v, want the URL without its trailing slash", cfg.GrafanaURL, err)
	}
	t.Setenv("CONSOLE_GRAFANA_URL", "")
	// The console answers only on its own address by default; "*" turns the
	// check off.
	if strings.Join(cfg.AllowedHosts, ",") != "localhost:8090,127.0.0.1:8090" {
		t.Fatalf("AllowedHosts default = %v", cfg.AllowedHosts)
	}
	t.Setenv("CONSOLE_ALLOWED_HOSTS", " localhost:18090 , console.internal ")
	if cfg, err := config.LoadConsole(); err != nil || strings.Join(cfg.AllowedHosts, ",") != "localhost:18090,console.internal" {
		t.Fatalf("CONSOLE_ALLOWED_HOSTS list: %v %v", cfg.AllowedHosts, err)
	}
	t.Setenv("CONSOLE_ALLOWED_HOSTS", "*")
	if cfg, err := config.LoadConsole(); err != nil || cfg.AllowedHosts != nil {
		t.Fatalf("CONSOLE_ALLOWED_HOSTS=*: %v %v, want nil (any host)", cfg.AllowedHosts, err)
	}
	t.Setenv("CONSOLE_ALLOWED_HOSTS", "")
	// Demo actions need both service tokens.
	t.Setenv("CONSOLE_DEMO_ACTIONS", "true")
	if _, err := config.LoadConsole(); err == nil || !strings.Contains(err.Error(), "CONSOLE_PAYMENTS_TOKEN") {
		t.Fatalf("demo actions without tokens accepted: %v", err)
	}
	t.Setenv("CONSOLE_ONBOARDING_TOKEN", "o")
	t.Setenv("CONSOLE_PAYMENTS_TOKEN", "p")
	if cfg, err := config.LoadConsole(); err != nil || !cfg.DemoActions {
		t.Fatalf("demo actions with tokens: %+v %v", cfg, err)
	}
}

func TestLoadMoneyOut(t *testing.T) {
	t.Setenv("MOM_DATABASE_URL", "postgres://x/money_out")
	t.Setenv("MOM_CLIENTS", "ops:9d121d994c8c0ac8cc7786f5c0c775588c389b87416c38dd89acdefde3757d21")
	t.Setenv("KAFKA_BROKERS", "k1:9092,k2:9092")
	cfg, err := config.LoadMoneyOut()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HTTPAddr != ":8085" || cfg.Group != "money-out-middleware" || len(cfg.KafkaBrokers) != 2 ||
		cfg.OutboxPoll != 200*time.Millisecond || cfg.OutboxBatch != 500 || cfg.ServiceName != "money-out-middleware" {
		t.Fatalf("defaults = %+v", cfg)
	}
}

func TestLoadMoneyOutRequiresItsOwnDatabase(t *testing.T) {
	t.Setenv("MOM_DATABASE_URL", "")
	t.Setenv("DATABASE_URL", "postgres://x/auth") // the core's: never used for MOM
	if _, err := config.LoadMoneyOut(); err == nil || !strings.Contains(err.Error(), "MOM_DATABASE_URL") {
		t.Fatalf("err = %v, want MOM_DATABASE_URL required", err)
	}
	t.Setenv("MOM_DATABASE_URL", "postgres://x/money_out")
	t.Setenv("MOM_CLIENTS", "ops:9d121d994c8c0ac8cc7786f5c0c775588c389b87416c38dd89acdefde3757d21")
	t.Setenv("OUTBOX_BATCH_SIZE", "0")
	if _, err := config.LoadMoneyOut(); err == nil {
		t.Fatal("OUTBOX_BATCH_SIZE=0 accepted")
	}
}

func TestLoadBankMiddleware(t *testing.T) {
	t.Setenv("MOM_PUBLIC_KEYS", "mom-1=AAAA")
	cfg, err := config.LoadBankMiddleware("bank-middleware-a")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ServiceName != "bank-middleware-a" || cfg.HTTPAddr != ":8086" || cfg.SignatureSkew != 5*time.Minute ||
		cfg.NonceCacheSize != 100000 || cfg.BankTimeout != 20*time.Second || len(cfg.KafkaBrokers) != 0 || cfg.PublicKeys != "mom-1=AAAA" {
		t.Fatalf("defaults = %+v", cfg)
	}
	t.Setenv("BMW_NAME", "bank-middleware-x")
	t.Setenv("KAFKA_BROKERS", "k:9092")
	t.Setenv("MOM_SIGNATURE_SKEW", "2m")
	if cfg, err = config.LoadBankMiddleware("bank-middleware-a"); err != nil || cfg.ServiceName != "bank-middleware-x" ||
		len(cfg.KafkaBrokers) != 1 || cfg.SignatureSkew != 2*time.Minute {
		t.Fatalf("overrides = %+v, %v", cfg, err)
	}
}

// A bank middleware without MOM's public keys would accept nothing; refuse to start.
func TestLoadBankMiddlewareNeedsKeys(t *testing.T) {
	t.Setenv("MOM_PUBLIC_KEYS", "")
	t.Setenv("MOM_PUBLIC_KEYS_FILE", "")
	if _, err := config.LoadBankMiddleware("b"); err == nil || !strings.Contains(err.Error(), "MOM_PUBLIC_KEYS") {
		t.Fatalf("err = %v", err)
	}
	f := t.TempDir() + "/keys"
	if err := os.WriteFile(f, []byte("mom-1=BBBB\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MOM_PUBLIC_KEYS_FILE", f)
	if cfg, err := config.LoadBankMiddleware("b"); err != nil || cfg.PublicKeys != "mom-1=BBBB" {
		t.Fatalf("from file: %+v %v", cfg, err)
	}
	for k, v := range map[string]string{"MOM_SIGNATURE_SKEW": "0s", "BMW_NONCE_CACHE_SIZE": "0", "BMW_BANK_TIMEOUT": "-1s"} {
		t.Run(k, func(t *testing.T) {
			t.Setenv(k, v)
			if _, err := config.LoadBankMiddleware("b"); err == nil {
				t.Fatalf("%s=%s accepted", k, v)
			}
		})
	}
}

// The ops API fails closed: no MOM_CLIENTS, no start.
func TestLoadMoneyOutRequiresClients(t *testing.T) {
	t.Setenv("MOM_DATABASE_URL", "postgres://x/money_out")
	t.Setenv("MOM_CLIENTS", "")
	if _, err := config.LoadMoneyOut(); err == nil || !strings.Contains(err.Error(), "MOM_CLIENTS") {
		t.Fatalf("err = %v, want MOM_CLIENTS required", err)
	}
}

func TestParseMoneyOutClients(t *testing.T) {
	const h1, h2 = "9d121d994c8c0ac8cc7786f5c0c775588c389b87416c38dd89acdefde3757d21", "ff15c6028c0197f8656b2745adece2ee0d037a6695303abaf56af4b89f64d57e"
	got, err := config.ParseMoneyOutClients(" ops:" + strings.ToUpper(h1) + " ; console:" + h2 + ";")
	if err != nil || len(got) != 2 || got[0].ID != "ops" || got[0].TokenHash != h1 || got[1].ID != "console" {
		t.Fatalf("got %+v, %v", got, err)
	}
	for name, v := range map[string]string{
		"empty":          " ; ",
		"no hash":        "ops",
		"extra field":    "ops:" + h1 + ":read",
		"short hash":     "ops:abc123",
		"non-hex hash":   "ops:" + strings.Repeat("z", 64),
		"bad id":         "Ops Team:" + h1,
		"duplicate id":   "ops:" + h1 + ";ops:" + h2,
		"duplicate hash": "ops:" + h1 + ";console:" + h1,
	} {
		_, err := config.ParseMoneyOutClients(v)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if strings.Contains(strings.ToLower(err.Error()), h1) {
			t.Errorf("%s: error contains the hash: %v", name, err)
		}
	}
}

// The routing file and how often it's checked for a change (P§3.1).
func TestLoadMoneyOutRouting(t *testing.T) {
	t.Setenv("MOM_DATABASE_URL", "postgres://x/money_out")
	t.Setenv("MOM_CLIENTS", "ops:9d121d994c8c0ac8cc7786f5c0c775588c389b87416c38dd89acdefde3757d21")
	cfg, err := config.LoadMoneyOut()
	if err != nil || cfg.RoutingFile != "config/money-out/routing.yaml" || cfg.RoutingReload != 5*time.Second {
		t.Fatalf("defaults = %q %s, %v", cfg.RoutingFile, cfg.RoutingReload, err)
	}
	t.Setenv("MOM_ROUTING_FILE", "/etc/money-out/routing.yaml")
	t.Setenv("MOM_ROUTING_RELOAD", "1s")
	if cfg, err = config.LoadMoneyOut(); err != nil || cfg.RoutingFile != "/etc/money-out/routing.yaml" || cfg.RoutingReload != time.Second {
		t.Fatalf("overrides = %q %s, %v", cfg.RoutingFile, cfg.RoutingReload, err)
	}
	t.Setenv("MOM_ROUTING_RELOAD", "0s")
	if _, err := config.LoadMoneyOut(); err == nil {
		t.Fatal("MOM_ROUTING_RELOAD=0s accepted")
	}
}

// Route health (orchestrator O1.3): the route_stats job's interval and the
// snapshot's window.
func TestLoadMoneyOutHealth(t *testing.T) {
	t.Setenv("MOM_DATABASE_URL", "postgres://x/money_out")
	t.Setenv("MOM_CLIENTS", "ops:9d121d994c8c0ac8cc7786f5c0c775588c389b87416c38dd89acdefde3757d21")
	cfg, err := config.LoadMoneyOut()
	if err != nil || cfg.HealthInterval != 10*time.Second || cfg.HealthWindow != 5*time.Minute {
		t.Fatalf("defaults = %s %s, %v", cfg.HealthInterval, cfg.HealthWindow, err)
	}
	t.Setenv("MOM_HEALTH_INTERVAL", "2s")
	t.Setenv("MOM_HEALTH_WINDOW", "1m")
	if cfg, err = config.LoadMoneyOut(); err != nil || cfg.HealthInterval != 2*time.Second || cfg.HealthWindow != time.Minute {
		t.Fatalf("overrides = %s %s, %v", cfg.HealthInterval, cfg.HealthWindow, err)
	}
	t.Setenv("MOM_HEALTH_WINDOW", "30s")
	if _, err := config.LoadMoneyOut(); err == nil || !strings.Contains(err.Error(), "MOM_HEALTH_WINDOW") {
		t.Fatalf("a window under a minute: %v", err)
	}
}

// Client policies (orchestrator O4.1): reloaded every 5 s by default, and
// at most 90 days ahead; both can be changed, and the cap stays 1-366.
func TestLoadMoneyOutPolicies(t *testing.T) {
	t.Setenv("MOM_DATABASE_URL", "postgres://x/money_out")
	t.Setenv("MOM_CLIENTS", "ops:9d121d994c8c0ac8cc7786f5c0c775588c389b87416c38dd89acdefde3757d21")
	cfg, err := config.LoadMoneyOut()
	if err != nil || cfg.PolicyReload != 5*time.Second || cfg.PolicyMaxDays != 90 || cfg.DeferRecheck != 30*time.Second || cfg.DispatchWait != time.Second ||
		cfg.PoolPatience != 500*time.Millisecond {
		t.Fatalf("defaults = %s %d %s %s %s, %v", cfg.PolicyReload, cfg.PolicyMaxDays, cfg.DeferRecheck, cfg.DispatchWait, cfg.PoolPatience, err)
	}
	t.Setenv("MOM_POLICY_RELOAD", "1s")
	t.Setenv("MOM_POLICY_MAX_DAYS", "30")
	t.Setenv("MOM_DEFER_RECHECK", "2s")
	t.Setenv("MOM_DISPATCH_WAIT", "300ms")
	t.Setenv("MOM_POOL_PATIENCE", "5s")
	if cfg, err = config.LoadMoneyOut(); err != nil || cfg.PolicyReload != time.Second || cfg.PolicyMaxDays != 30 || cfg.DeferRecheck != 2*time.Second ||
		cfg.DispatchWait != 300*time.Millisecond || cfg.PoolPatience != 5*time.Second {
		t.Fatalf("overrides = %s %d %s %s, %v", cfg.PolicyReload, cfg.PolicyMaxDays, cfg.DeferRecheck, cfg.DispatchWait, err)
	}
	for _, bad := range []string{"0", "367"} {
		t.Setenv("MOM_POLICY_MAX_DAYS", bad)
		if _, err := config.LoadMoneyOut(); err == nil || !strings.Contains(err.Error(), "MOM_POLICY_MAX_DAYS") {
			t.Fatalf("MOM_POLICY_MAX_DAYS=%s: %v", bad, err)
		}
	}
}

// Dispatch (M4.2) is on when MOM_BANK_MIDDLEWARES names endpoints; then
// MOM's signing key is required and the timings must fit together.
func TestLoadMoneyOutDispatch(t *testing.T) {
	t.Setenv("MOM_DATABASE_URL", "postgres://x/money_out")
	t.Setenv("MOM_CLIENTS", "ops:9d121d994c8c0ac8cc7786f5c0c775588c389b87416c38dd89acdefde3757d21")
	cfg, err := config.LoadMoneyOut()
	if err != nil || len(cfg.BankMiddlewares) != 0 {
		t.Fatalf("without endpoints: %+v, %v", cfg.BankMiddlewares, err)
	}
	t.Setenv("MOM_BANK_MIDDLEWARES", "bank-middleware-a=http://bank-middleware-a:8086, bank-middleware-b=http://bank-middleware-b:8086")
	if _, err := config.LoadMoneyOut(); err == nil || !strings.Contains(err.Error(), "MOM_SIGNING_KEY") {
		t.Fatalf("err = %v, want the signing key required", err)
	}
	t.Setenv("MOM_SIGNING_KEY", "c2VlZA==")
	cfg, err = config.LoadMoneyOut()
	if err != nil || cfg.BankMiddlewares["bank-middleware-b"] != "http://bank-middleware-b:8086" || len(cfg.BankMiddlewares) != 2 ||
		cfg.SigningKey != "c2VlZA==" || cfg.SigningKID != "mom-1" || cfg.BMWTimeout != 25*time.Second || cfg.InquiryInterval != 5*time.Second ||
		cfg.InquiryFor != 30*time.Minute || cfg.StaleDispatch != time.Minute || cfg.RetryBase != time.Second || cfg.RetryMax != 30*time.Second ||
		cfg.BankEventsGroup != "money-out-middleware-bank-events" {
		t.Fatalf("cfg = %+v, %v", cfg, err)
	}
	f := t.TempDir() + "/mom-signing.key"
	if err := os.WriteFile(f, []byte("ZmlsZQ==\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MOM_SIGNING_KEY", "")
	t.Setenv("MOM_SIGNING_KEY_FILE", f)
	if cfg, err = config.LoadMoneyOut(); err != nil || cfg.SigningKey != "ZmlsZQ==" {
		t.Fatalf("from file: %q, %v", cfg.SigningKey, err)
	}
	for k, v := range map[string]string{
		"MOM_STALE_DISPATCH":   "20s", // not longer than MOM_BMW_TIMEOUT: a live call would be inquired as stale
		"MOM_BANK_MIDDLEWARES": "bank-middleware-a",
		"MOM_RETRY_MAX":        "100ms", // below MOM_RETRY_BASE
	} {
		t.Run(k, func(t *testing.T) {
			t.Setenv(k, v)
			if _, err := config.LoadMoneyOut(); err == nil {
				t.Fatalf("%s=%s accepted", k, v)
			}
		})
	}
}

// Circuit breaker thresholds (P§3.3). The probe timeout is
// MOM_STALE_DISPATCH: a probe older than that was interrupted.
func TestLoadMoneyOutBreaker(t *testing.T) {
	t.Setenv("MOM_DATABASE_URL", "postgres://x/money_out")
	t.Setenv("MOM_CLIENTS", "ops:9d121d994c8c0ac8cc7786f5c0c775588c389b87416c38dd89acdefde3757d21")
	cfg, err := config.LoadMoneyOut()
	b := cfg.Breaker
	if err != nil || b.Failures != 5 || b.Window != time.Minute || b.ErrorRatePercent != 50 || b.MinCalls != 10 || b.Cooldown != 30*time.Second ||
		b.Probes != 1 || b.ProbeTimeout != cfg.StaleDispatch {
		t.Fatalf("defaults = %+v, %v", b, err)
	}
	t.Setenv("MOM_BREAKER_FAILURES", "3")
	t.Setenv("MOM_BREAKER_COOLDOWN", "5s")
	if cfg, err = config.LoadMoneyOut(); err != nil || cfg.Breaker.Failures != 3 || cfg.Breaker.Cooldown != 5*time.Second {
		t.Fatalf("overrides = %+v, %v", cfg.Breaker, err)
	}
	for k, v := range map[string]string{"MOM_BREAKER_FAILURES": "0", "MOM_BREAKER_ERROR_RATE": "120", "MOM_BREAKER_PROBES": "0"} {
		t.Run(k, func(t *testing.T) {
			t.Setenv(k, v)
			if _, err := config.LoadMoneyOut(); err == nil {
				t.Fatalf("%s=%s accepted", k, v)
			}
		})
	}
}

// Shadow mode (orchestrator O2.3, T§8.5): which routing engine acts.
func TestLoadMoneyOutRoutingMode(t *testing.T) {
	t.Setenv("MOM_DATABASE_URL", "postgres://x/money_out")
	t.Setenv("MOM_CLIENTS", "ops:9d121d994c8c0ac8cc7786f5c0c775588c389b87416c38dd89acdefde3757d21")
	cfg, err := config.LoadMoneyOut()
	if err != nil || cfg.RoutingMode != "v1" {
		t.Fatalf("default = %q, %v", cfg.RoutingMode, err)
	}
	for _, m := range []string{"v1", "shadow", "active"} {
		t.Setenv("MOM_ROUTING_MODE", m)
		if cfg, err = config.LoadMoneyOut(); err != nil || cfg.RoutingMode != m {
			t.Fatalf("%s = %q, %v", m, cfg.RoutingMode, err)
		}
	}
	t.Setenv("MOM_ROUTING_MODE", "v2")
	if _, err := config.LoadMoneyOut(); err == nil || !strings.Contains(err.Error(), "MOM_ROUTING_MODE") {
		t.Fatalf("MOM_ROUTING_MODE=v2 accepted: %v", err)
	}
}
