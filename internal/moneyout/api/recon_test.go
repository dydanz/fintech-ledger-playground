package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"fintech-ledger-playground/internal/config"
	"fintech-ledger-playground/internal/logger"
	moapi "fintech-ledger-playground/internal/moneyout/api"
	"fintech-ledger-playground/internal/moneyout/repository"
	"fintech-ledger-playground/internal/token"
)

type fakeRecon struct{ asked time.Time }

func (f *fakeRecon) LatestReconRun(_ context.Context, d time.Time) (repository.ReconRun, []repository.ReconException, error) {
	f.asked = d
	if d.Format(time.DateOnly) != "2026-11-29" {
		return repository.ReconRun{}, nil, repository.ErrReconNotFound
	}
	day := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	at := time.Date(2026, 11, 29, 18, 0, 5, 0, time.UTC)
	return repository.ReconRun{ID: 7, BusinessDate: day, Trigger: "schedule", Status: "ok", StartedAt: at, FinishedAt: &at,
			Totals: json.RawMessage(`{"transfers":2,"matched":1,"mismatched":1}`)},
		[]repository.ReconException{{ID: 1, RunID: 7, BusinessDate: day, TransferID: id, Check: 1, Type: "bank_status_mismatch",
			MOMValue: "FAILED", ExternalValue: "SUCCEEDED", BankMiddleware: "bank-middleware-a", Rail: "BIFAST", AttemptNo: 1, CreatedAt: at}}, nil
}

// GET /reconciliation/{date} (P§3.7): the date's latest run, its report and
// the exceptions raised for the date.
func TestGetReconciliation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	f := &fakeRecon{}
	r, err := moapi.NewRouter(moapi.Deps{Logger: logger.New(&bytes.Buffer{}, slog.LevelDebug, "money-out-middleware"),
		Transfers: fakeReader{}, Recon: f, Ready: func(context.Context) error { return nil },
		Clients: []config.MoneyOutClient{{ID: "ops", TokenHash: token.Hash(opsTok)}}})
	if err != nil {
		t.Fatal(err)
	}
	code, body := get(t, r, "/reconciliation/2026-11-29")
	if code != http.StatusOK {
		t.Fatalf("code %d %v", code, body)
	}
	run, _ := body["run"].(map[string]any)
	report, _ := run["report"].(map[string]any)
	exs, _ := body["exceptions"].([]any)
	if run["run_id"] != 7.0 || run["business_date"] != "2026-11-29" || run["status"] != "ok" || report["mismatched"] != 1.0 || len(exs) != 1 {
		t.Fatalf("body = %v", body)
	}
	ex := exs[0].(map[string]any)
	if ex["type"] != "bank_status_mismatch" || ex["transfer_id"] != id || ex["mom_value"] != "FAILED" || ex["external_value"] != "SUCCEEDED" ||
		ex["check"] != 1.0 || ex["bank_middleware"] != "bank-middleware-a" || ex["attempt_no"] != 1.0 {
		t.Fatalf("exception = %v", ex)
	}
	if f.asked.Format(time.DateOnly) != "2026-11-29" {
		t.Fatalf("asked for %v", f.asked)
	}
	if code, body := get(t, r, "/reconciliation/2026-11-28"); code != http.StatusNotFound || body["error"].(map[string]any)["code"] != "recon_not_found" {
		t.Fatalf("no run: %d %v", code, body)
	}
	for _, bad := range []string{"2026-13-01", "yesterday", "2026-11-29T00:00:00Z"} {
		if code, _ := get(t, r, "/reconciliation/"+bad); code != http.StatusBadRequest {
			t.Fatalf("%s: %d", bad, code)
		}
	}
	if code, _, _ := getWith(t, r, "/reconciliation/2026-11-29", ""); code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", code)
	}
}
