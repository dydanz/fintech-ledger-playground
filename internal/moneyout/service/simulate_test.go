//go:build integration

package service_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"fintech-ledger-playground/internal/config"
	"fintech-ledger-playground/internal/ledger"
	"fintech-ledger-playground/internal/logger"
	moapi "fintech-ledger-playground/internal/moneyout/api"
	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/routing"
	"fintech-ledger-playground/internal/moneyout/service"
	"fintech-ledger-playground/internal/token"
)

// O2.5: POST /routing/simulate and the router agree. The router routes a
// transfer in active mode; simulate, given the same transfer, time and
// config, returns the same decision v2.
func TestSimulateMatchesRouter(t *testing.T) {
	e := newEnv(t)
	ids := []string{e.receiveAt("022", "1000000.00"), e.receiveAt("014", "1000000.00"), e.receiveAt("022", "300000000.00")}
	r := e.modeRouter(service.RoutingActive)
	if err := r.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	v1, _ := routing.ParseMode([]byte(shadowRoutes), routing.Deps{Health: noMeasurements{}}, routing.ModeV1)
	v2, _ := routing.ParseMode([]byte(shadowRoutes), routing.Deps{Health: noMeasurements{}}, routing.ModeV2)
	gin.SetMode(gin.TestMode)
	api, err := moapi.NewRouter(moapi.Deps{Logger: logger.New(&bytes.Buffer{}, slog.LevelDebug, "money-out-middleware"), Transfers: e.store,
		Ready: func(context.Context) error { return nil }, Clients: []config.MoneyOutClient{{ID: "ops", TokenHash: token.Hash("ops-token")}},
		Simulator: &moapi.Simulator{Routes: modeRoutes{v1, v2}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		tr, _, err := e.store.GetTransfer(e.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		stored := decisionOf(t, tr.Routing)
		body, _ := json.Marshal(map[string]any{"transfer": map[string]any{"transfer_id": id,
			"amount":    contract.AmountOf(ledger.Money{Amount: tr.Amount, Currency: tr.Currency}),
			"bank_code": tr.BankCode, "service_class": tr.ServiceClass}, "at": stored.RoutedAt})
		req := httptest.NewRequest(http.MethodPost, "/routing/simulate", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer ops-token")
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		var out struct{ Decision json.RawMessage }
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("%s: %d %s", id, rec.Code, rec.Body)
		}
		want, _ := json.Marshal(stored)
		got, _ := json.Marshal(decisionOf(t, out.Decision))
		if string(got) != string(want) {
			t.Fatalf("%s: simulate %s\nrouter   %s", id, got, want)
		}
	}
}

// O2.5: the replay runs a day's routed transfers through the live and a
// candidate config, each with the route health of the transfer's own
// routing time (route_stats, kept 30 days) and the drains its stored
// decision recorded, and counts the first routes that change.
func TestReplayCountsChanges(t *testing.T) {
	e := newEnv(t)
	now := time.Now()
	h := &liveHealth{}
	deps := routing.Deps{Health: h}
	v1, _ := routing.ParseMode([]byte(rerouteRoutes), deps, routing.ModeV1)
	v2, _ := routing.ParseMode([]byte(rerouteRoutes), deps, routing.ModeV2)
	router := service.NewRouter(e.store, modeRoutes{v1, v2}, func() time.Time { return now }).WithMode(service.RoutingActive)

	plain := e.receiveAt("022", "1000000.00")
	if err := router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	h.set("bmw-c/BIFAST", routing.RouteHealth{State: "down", Drained: true}) // drained while the next one is routed
	drainedC := e.receiveAt("022", "1000000.00")
	if err := router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	yesterday := e.receiveAt("022", "1000000.00")
	if err := router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.DB().Exec(e.ctx, `UPDATE transfers SET created_at = created_at - interval '1 day' WHERE transfer_id = $1`, yesterday); err != nil {
		t.Fatal(err)
	}
	day := now.In(service.WIB)
	in := service.ReplayInput{Live: []byte(rerouteRoutes), Mode: routing.ModeV2, Day: day, Window: 5 * time.Minute}

	in.Candidate = []byte(rerouteRoutes)
	rep, err := service.Replay(e.ctx, e.store, in)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Transfers != 2 || rep.Changed != 0 || len(rep.Changes) != 0 || rep.LiveFirst["bmw-a/BIFAST"] != 2 {
		t.Fatalf("same config: %+v", rep)
	}

	// Without bmw-a: the plain transfer moves to bmw-c; the one routed while
	// bmw-c was drained moves to bmw-d, as it would have then.
	in.Candidate = []byte(strings.Replace(rerouteRoutes, "{name: bmw-a, rails: [BIFAST],", "{name: bmw-a, rails: [BIFAST], enabled: false,", 1))
	if rep, err = service.Replay(e.ctx, e.store, in); err != nil {
		t.Fatal(err)
	}
	if rep.Transfers != 2 || rep.Changed != 2 || rep.Changes["bmw-a/BIFAST → bmw-c/BIFAST"] != 1 || rep.Changes["bmw-a/BIFAST → bmw-d/BIFAST"] != 1 {
		t.Fatalf("without bmw-a: %+v (transfers %s, %s)", rep, plain, drainedC)
	}

	// bmw-c failed most of its calls in the minutes before: replayed with
	// that health, both move to bmw-d.
	minute := now.Add(-2 * time.Minute).Truncate(time.Minute)
	if _, err := e.store.DB().Exec(e.ctx, `INSERT INTO route_stats (bank_middleware, rail, minute, calls, succeeded, failed_counted,
		first_answer_hist, final_hist) VALUES ('bmw-c', 'BIFAST', $1, 200, 40, 160, $2, $2)`, minute, make([]int64, 12)); err != nil {
		t.Fatal(err)
	}
	if rep, err = service.Replay(e.ctx, e.store, in); err != nil {
		t.Fatal(err)
	}
	if rep.Changed != 2 || rep.Changes["bmw-a/BIFAST → bmw-d/BIFAST"] != 2 {
		t.Fatalf("with bmw-c's bad minutes: %+v", rep)
	}
	if txt := rep.Text(); !strings.Contains(txt, "first route changes: 2 (100.00 %)") || !strings.Contains(txt, "bmw-a/BIFAST → bmw-d/BIFAST") {
		t.Fatalf("text report:\n%s", txt)
	}
	if rep.Day != day.Format(time.DateOnly) || rep.Engine != "v2" || rep.LiveVersion == "" || rep.CandidateVersion == "" || rep.LiveVersion == rep.CandidateVersion {
		t.Fatalf("report header: %+v", rep)
	}

	// A candidate that doesn't validate: no replay, every problem.
	in.Candidate = []byte(strings.Replace(rerouteRoutes, "BIFAST: {max: 250000000}", "BIFAST: {max: -1}", 1))
	if _, err := service.Replay(e.ctx, e.store, in); err == nil || !strings.Contains(err.Error(), "negative") {
		t.Fatalf("invalid candidate: %v", err)
	}
}
