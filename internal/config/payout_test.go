package config_test

import (
	"fintech-ledger-playground/internal/config"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func setPayoutEnv(t *testing.T) {
	t.Helper()
	t.Setenv("PAYOUT_DATABASE_URL", "postgres://x")
	t.Setenv("PAYOUT_CLIENTS", "payments:"+hashA)
	t.Setenv("PAYOUT_LEDGER_URL", "http://ledger-api:8081")
	t.Setenv("PAYOUT_LEDGER_TOKEN", "dev-payout-token")
}

func TestLoadPayoutDefaults(t *testing.T) {
	setPayoutEnv(t)
	cfg, err := config.LoadPayout()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ServiceName != "payout-adapter" || cfg.HTTPAddr != ":8087" || cfg.LedgerURL != "http://ledger-api:8081" ||
		cfg.LedgerTimeout != 5*time.Second || cfg.ResumeInterval != time.Second || cfg.RetryBase != time.Second ||
		cfg.RetryMax != 30*time.Second || cfg.OutboxBatch != 500 || cfg.ResultsGroup != "payout-adapter-results" || len(cfg.Clients) != 1 || cfg.Clients[0].ID != "payments" ||
		cfg.InFlightMaxAge != 2*time.Hour || cfg.InFlightCheck != time.Minute {
		t.Fatalf("defaults: %+v", cfg)
	}
}

func TestLoadPayoutRequired(t *testing.T) {
	for _, k := range []string{"PAYOUT_DATABASE_URL", "PAYOUT_CLIENTS", "PAYOUT_LEDGER_URL", "PAYOUT_LEDGER_TOKEN"} {
		t.Run(k, func(t *testing.T) {
			setPayoutEnv(t)
			t.Setenv(k, "")
			_, err := config.LoadPayout()
			if err == nil || !strings.Contains(err.Error(), k) {
				t.Fatalf("err = %v, want one naming %s", err, k)
			}
		})
	}
}

func TestLoadPayoutRejects(t *testing.T) {
	for name, set := range map[string][2]string{
		"bad clients":   {"PAYOUT_CLIENTS", "payments:nothex"},
		"bad url":       {"PAYOUT_LEDGER_URL", "ledger-api:8081"},
		"zero timeout":  {"PAYOUT_LEDGER_TIMEOUT", "0s"},
		"retry max low": {"PAYOUT_RETRY_MAX", "10ms"},
		"zero max age":  {"PAYOUT_IN_FLIGHT_MAX_AGE", "0s"},
		"bad check":     {"PAYOUT_IN_FLIGHT_CHECK", "soon"},
	} {
		t.Run(name, func(t *testing.T) {
			setPayoutEnv(t)
			t.Setenv(set[0], set[1])
			_, err := config.LoadPayout()
			if err == nil || !strings.Contains(err.Error(), set[0]) {
				t.Fatalf("err = %v, want one naming %s", err, set[0])
			}
			if strings.Contains(err.Error(), "dev-payout-token") {
				t.Fatal("error leaks the ledger token")
			}
		})
	}
}

func TestLoadPayoutTokenFile(t *testing.T) {
	setPayoutEnv(t)
	t.Setenv("PAYOUT_LEDGER_TOKEN", "")
	f := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(f, []byte("from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PAYOUT_LEDGER_TOKEN_FILE", f)
	cfg, err := config.LoadPayout()
	if err != nil || cfg.LedgerToken != "from-file" {
		t.Fatalf("token from file: %v", err)
	}
}

func TestParsePayoutClientsNamesItsVariable(t *testing.T) {
	_, err := config.ParsePayoutClients("payments:" + hashA + ";payments:" + hashB)
	if err == nil || !strings.Contains(err.Error(), "PAYOUT_CLIENTS") || strings.Contains(err.Error(), "MOM_CLIENTS") {
		t.Fatalf("err = %v", err)
	}
}

// PAYOUT_ROUTE_HINT_CLIENTS (orchestrator O4.4): none by default; each must
// be a client in PAYOUT_CLIENTS.
func TestLoadPayoutHintClients(t *testing.T) {
	setPayoutEnv(t)
	if cfg, err := config.LoadPayout(); err != nil || len(cfg.HintClients) != 0 {
		t.Fatalf("default = %v, %v; want none", cfg.HintClients, err)
	}
	t.Setenv("PAYOUT_ROUTE_HINT_CLIENTS", "payments")
	if cfg, err := config.LoadPayout(); err != nil || len(cfg.HintClients) != 1 || cfg.HintClients[0] != "payments" {
		t.Fatalf("payments = %v, %v", cfg.HintClients, err)
	}
	t.Setenv("PAYOUT_ROUTE_HINT_CLIENTS", "payments,refunds")
	if _, err := config.LoadPayout(); err == nil || !strings.Contains(err.Error(), `PAYOUT_ROUTE_HINT_CLIENTS: "refunds"`) {
		t.Fatalf("unknown client: %v", err)
	}
}
