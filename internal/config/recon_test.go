package config_test

import (
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/config"
)

func setMOM(t *testing.T) {
	t.Helper()
	t.Setenv("MOM_DATABASE_URL", "postgres://x/money_out")
	t.Setenv("MOM_CLIENTS", "ops:9d121d994c8c0ac8cc7786f5c0c775588c389b87416c38dd89acdefde3757d21")
}

func TestLoadMoneyOutRecon(t *testing.T) {
	setMOM(t)
	cfg, err := config.LoadMoneyOut()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ReconAt != time.Hour || cfg.ReconStaleAfter != 24*time.Hour || cfg.ReconAckAfter != 15*time.Minute ||
		cfg.ReconJournalSettle != time.Minute || cfg.LedgerURL != "" || cfg.LedgerTimeout != 5*time.Second {
		t.Fatalf("defaults: %+v", cfg)
	}
	t.Setenv("MOM_RECON_AT", "02:30")
	t.Setenv("MOM_LEDGER_URL", "http://ledger-api:8081/")
	t.Setenv("MOM_LEDGER_TOKEN", "dev-money-out-token")
	if cfg, err = config.LoadMoneyOut(); err != nil || cfg.ReconAt != 150*time.Minute || cfg.LedgerURL != "http://ledger-api:8081" ||
		cfg.LedgerToken != "dev-money-out-token" {
		t.Fatalf("set: %+v %v", cfg, err)
	}
}

func TestLoadMoneyOutReconRejects(t *testing.T) {
	for k, v := range map[string]string{
		"MOM_RECON_AT":          "25:00",
		"MOM_RECON_STALE_AFTER": "0s",
		"MOM_LEDGER_URL":        "ledger-api:8081",
	} {
		t.Run(k, func(t *testing.T) {
			setMOM(t)
			t.Setenv(k, v)
			if _, err := config.LoadMoneyOut(); err == nil || !strings.Contains(err.Error(), k) {
				t.Fatalf("err = %v", err)
			}
		})
	}
	setMOM(t)
	t.Setenv("MOM_LEDGER_URL", "http://ledger-api:8081")
	if _, err := config.LoadMoneyOut(); err == nil || !strings.Contains(err.Error(), "MOM_LEDGER_TOKEN") {
		t.Fatalf("a ledger URL without a token: %v", err)
	}
}
