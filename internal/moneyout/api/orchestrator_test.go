package api_test

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"fintech-ledger-playground/internal/config"
	"fintech-ledger-playground/internal/logger"
	moapi "fintech-ledger-playground/internal/moneyout/api"
	"fintech-ledger-playground/internal/moneyout/breaker"
	"fintech-ledger-playground/internal/moneyout/health"
	"fintech-ledger-playground/internal/moneyout/repository"
	"fintech-ledger-playground/internal/token"
)

type fakeHealth struct{ routes []health.RouteHealth }

func (f fakeHealth) All() []health.RouteHealth   { return f.routes }
func (fakeHealth) LoadedAt() time.Time           { return time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC) }
func (fakeHealth) Thresholds() health.Thresholds { return health.DefaultThresholds }

type fakeSLA struct {
	got  *[3]any
	rows []repository.SLAClass
}

func (f fakeSLA) SLA(_ context.Context, class string, from, to time.Time) ([]repository.SLAClass, error) {
	*f.got = [3]any{class, from, to}
	return f.rows, nil
}

func orchRouter(t *testing.T, h moapi.HealthReader, s moapi.SLAReader, b ...breaker.Row) http.Handler {
	t.Helper()
	var bl moapi.BreakerLister
	if len(b) > 0 {
		bl = fakeBreakers(b)
	}
	gin.SetMode(gin.TestMode)
	r, err := moapi.NewRouter(moapi.Deps{Logger: logger.New(&bytes.Buffer{}, slog.LevelDebug, "money-out-middleware"),
		Transfers: fakeReader{}, Ready: func(context.Context) error { return nil },
		Clients: []config.MoneyOutClient{{ID: "ops", TokenHash: token.Hash(opsTok)}}, Health: h, SLA: s, Breakers: bl})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// O1.4: every route the snapshot knows is listed, a configured route without
// traffic too, with no rates rather than a made-up 0 %.
func TestRoutesHealthShowsEveryRoute(t *testing.T) {
	busy := health.RouteHealth{Route: health.Route{BankMiddleware: "bank-middleware-a", Rail: "BIFAST"}, State: health.Degraded,
		StateReason: "low_success", Window: health.StatsOf(health.Counts{Calls: 40, Succeeded: 36, FailedCounted: 4})}
	busy.Window.FirstAnswerP95, busy.Window.FirstAnswers = 1500*time.Millisecond, 40
	idle := health.RouteHealth{Route: health.Route{BankMiddleware: "bank-middleware-d", Rail: "RTGS"}, State: health.Healthy}
	open := breaker.Row{BankMiddleware: "bank-middleware-d", Rail: "RTGS", State: breaker.Open, Version: 1}
	code, m := get(t, orchRouter(t, fakeHealth{[]health.RouteHealth{busy, idle}}, nil, open), "/routes/health")
	if code != 200 {
		t.Fatalf("status %d: %v", code, m)
	}
	routes := m["routes"].([]any)
	if len(routes) != 2 || m["window"] != "5m0s" || m["refreshed_at"] != "2026-12-10T03:00:00Z" {
		t.Fatalf("body = %v", m)
	}
	a := routes[0].(map[string]any)
	w := a["window"].(map[string]any)
	if a["state"] != "degraded" || a["state_reason"] != "low_success" || w["calls"] != 40.0 || w["success_rate"] != 0.9 ||
		w["first_answer_p95_ms"] != 1500.0 || a["breaker"] != "CLOSED" {
		t.Fatalf("busy route = %v", a)
	}
	d := routes[1].(map[string]any)
	dw := d["window"].(map[string]any)
	if d["rail"] != "RTGS" || d["state"] != "healthy" || d["breaker"] != "OPEN" || dw["calls"] != 0.0 || dw["success_rate"] != nil || dw["first_answer_p95_ms"] != nil {
		t.Fatalf("idle route = %v", d)
	}
	if a["drained"] != false || a["drained_by"] != nil {
		t.Fatalf("an undrained route shows a drain: %v", a)
	}
}

// O2.2: a drained route shows who drained it, why and when.
func TestRoutesHealthShowsDrain(t *testing.T) {
	at := time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC)
	drained := health.RouteHealth{Route: health.Route{BankMiddleware: "bank-middleware-a", Rail: "BIFAST"}, State: health.Down,
		StateReason: "drained", Drained: true, DrainedBy: "ops-alice", DrainReason: "bank A planned upgrade", DrainedAt: at}
	code, m := get(t, orchRouter(t, fakeHealth{[]health.RouteHealth{drained}}, nil), "/routes/health")
	a := m["routes"].([]any)[0].(map[string]any)
	if code != 200 || a["state"] != "down" || a["state_reason"] != "drained" || a["drained"] != true || a["drained_by"] != "ops-alice" ||
		a["drain_reason"] != "bank A planned upgrade" || a["drained_at"] != "2026-12-11T02:00:00Z" {
		t.Fatalf("drained route = %v", a)
	}
	if code, _ := get(t, orchRouter(t, nil, nil), "/routes/health"); code != 404 {
		t.Fatalf("without a snapshot: %d, want 404 (route not served)", code)
	}
}

type fakeCoverage struct {
	fakeHealth
	classes []health.ClassCoverage
}

func (f fakeCoverage) Classes() []health.ClassCoverage { return f.classes }

// O6.1: each class's open and up routes, with its status: ok, or
// single_route / no_route as money-out-single-route alerts on.
func TestRoutesHealthShowsClassCoverage(t *testing.T) {
	d := health.Route{BankMiddleware: "bank-middleware-d", Rail: "BIFAST"}
	a := health.Route{BankMiddleware: "bank-middleware-a", Rail: "BIFAST"}
	f := fakeCoverage{classes: []health.ClassCoverage{
		{Class: "instant", Open: []health.Route{a, d}, Up: []health.Route{d}},
		{Class: "high_value", Open: []health.Route{}, Up: []health.Route{}},
	}}
	code, m := get(t, orchRouter(t, f, nil), "/routes/health")
	cs, _ := m["classes"].([]any)
	if code != 200 || len(cs) != 2 {
		t.Fatalf("status %d: %v", code, m)
	}
	i, h := cs[0].(map[string]any), cs[1].(map[string]any)
	up := i["up"].([]any)
	if i["service_class"] != "instant" || i["status"] != "single_route" || len(i["open"].([]any)) != 2 || len(up) != 1 ||
		up[0].(map[string]any)["bank_middleware"] != "bank-middleware-d" || h["status"] != "ok" || len(h["open"].([]any)) != 0 {
		t.Fatalf("classes = %v", cs)
	}
	if _, m := get(t, orchRouter(t, fakeHealth{}, nil), "/routes/health"); m["classes"] != nil {
		t.Fatalf("a reader without coverage shows classes: %v", m["classes"])
	}
}

// O1.4: GET /sla's parameters: the class, from and to (RFC 3339 or a date);
// by default the last 24 hours, every class.
func TestSLAParameters(t *testing.T) {
	var got [3]any
	h := orchRouter(t, nil, fakeSLA{got: &got, rows: []repository.SLAClass{{Class: "instant", Total: 3}}})
	code, m := get(t, h, "/sla")
	from, to := got[1].(time.Time), got[2].(time.Time)
	if code != 200 || got[0] != "" || to.Sub(from) != 24*time.Hour || time.Since(to) > time.Minute {
		t.Fatalf("defaults: %d %v %v", code, m, got)
	}
	if code, _ = get(t, h, "/sla?class=high_value&from=2026-12-01&to=2026-12-08T00:00:00%2B07:00"); code != 200 || got[0] != "high_value" ||
		!got[1].(time.Time).Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) ||
		!got[2].(time.Time).Equal(time.Date(2026, 12, 7, 17, 0, 0, 0, time.UTC)) {
		t.Fatalf("explicit: %d %v", code, got)
	}
	for name, q := range map[string]string{
		"unknown class": "?class=express",
		"bad from":      "?from=yesterday",
		"to before":     "?from=2026-12-08&to=2026-12-01",
		"over 31 days":  "?from=2026-10-01&to=2026-12-01",
	} {
		if code, m := get(t, h, "/sla"+q); code != 400 || m["error"].(map[string]any)["code"] != "invalid_input" {
			t.Errorf("%s: %d %v", name, code, m)
		}
	}
}
