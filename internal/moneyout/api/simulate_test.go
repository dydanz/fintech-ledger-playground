package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"fintech-ledger-playground/internal/config"
	"fintech-ledger-playground/internal/logger"
	moapi "fintech-ledger-playground/internal/moneyout/api"
	"fintech-ledger-playground/internal/moneyout/routing"
	"fintech-ledger-playground/internal/token"
)

// simRoutes ranks BIFAST bmw-a, then bmw-c, by declared availability.
const simRoutes = `
version: 2
currency: IDR
rail_order: [BIFAST]
bank_middlewares:
  - {name: bmw-a, rails: [BIFAST], declared_sla: {availability: 99.9, p95_final: 10s}}
  - {name: bmw-c, rails: [BIFAST], declared_sla: {availability: 99.5, p95_final: 10s}}
limits:
  BIFAST: {max: 250000000}
service_classes:
  instant: {match: {max: 250000000}, rails: [BIFAST], target_p95: 60s, deadline: 15m, weights: {risk: 1}}
  high_value: {match: {min: 250000001}, rails: [BIFAST], target_p95: 30m, deadline: 30m, weights: {risk: 1}}
filters: [bmw_enabled, rail_capability, amount_rail_limits]
scorers: [risk]
`

type chains struct{ v2 *routing.Chain }

func (c chains) ChainFor(routing.Mode) *routing.Chain { return c.v2 }

func simRouter(t *testing.T) http.Handler {
	t.Helper()
	c, err := routing.ParseMode([]byte(simRoutes), routing.Deps{}, routing.ModeV2)
	if err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	r, err := moapi.NewRouter(moapi.Deps{Logger: logger.New(&bytes.Buffer{}, slog.LevelDebug, "money-out-middleware"),
		Transfers: fakeReader{}, Ready: func(context.Context) error { return nil },
		Clients:   []config.MoneyOutClient{{ID: "ops", TokenHash: token.Hash(opsTok)}},
		Simulator: &moapi.Simulator{Routes: chains{c}}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func simulate(t *testing.T, h http.Handler, auth string, body any) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/routing/simulate", bytes.NewReader(b))
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var m map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &m)
	return rec.Code, m
}

func transferBody(extra map[string]any) map[string]any {
	b := map[string]any{"transfer": map[string]any{"transfer_id": "t-1", "amount": map[string]any{"value": "1000000.00", "currency": "IDR"},
		"bank_code": "022"}, "at": "2026-11-25T03:00:00Z"}
	for k, v := range extra {
		b[k] = v
	}
	return b
}

func firstRoute(t *testing.T, m map[string]any) string {
	t.Helper()
	d, _ := m["decision"].(map[string]any)
	cs, _ := d["candidates"].([]any)
	if len(cs) == 0 {
		return ""
	}
	c := cs[0].(map[string]any)
	return c["bank_middleware"].(string) + "/" + c["rail"].(string)
}

// O2.5: the live config's decision v2, read-only, at the time asked.
func TestSimulateLiveConfig(t *testing.T) {
	code, m := simulate(t, simRouter(t), authHdr, transferBody(nil))
	if code != 200 || m["config"] != "live" || m["at"] != "2026-11-25T03:00:00Z" || firstRoute(t, m) != "bmw-a/BIFAST" {
		t.Fatalf("%d %v", code, m)
	}
	if d := m["decision"].(map[string]any); d["version"] != 2.0 || d["scores"] == nil {
		t.Fatalf("not a decision v2: %v", d)
	}
}

// A candidate routing.yaml routes instead of the live one: here bmw-a is
// disabled, so bmw-c comes first.
func TestSimulateCandidateConfig(t *testing.T) {
	cand := strings.Replace(simRoutes, "{name: bmw-a, rails: [BIFAST],", "{name: bmw-a, rails: [BIFAST], enabled: false,", 1)
	code, m := simulate(t, simRouter(t), authHdr, transferBody(map[string]any{"routing_yaml": cand}))
	if code != 200 || m["config"] != "candidate" || firstRoute(t, m) != "bmw-c/BIFAST" {
		t.Fatalf("%d %v", code, m)
	}
}

// T§8.6: an invalid candidate is refused with every problem listed, so an
// operator fixes them in one go.
func TestSimulateRefusesInvalidConfig(t *testing.T) {
	bad := strings.Replace(simRoutes, "weights: {risk: 1}}\n  high_value", "weights: {risk: 0.5}}\n  high_value", 1)
	bad = strings.Replace(bad, "BIFAST: {max: 250000000}", "BIFAST: {max: -1}", 1)
	code, m := simulate(t, simRouter(t), authHdr, transferBody(map[string]any{"routing_yaml": bad}))
	ps, _ := m["problems"].([]any)
	e, _ := m["error"].(map[string]any)
	if code != 400 || e["code"] != "invalid_config" || len(ps) != 2 {
		t.Fatalf("%d %v", code, m)
	}
	joined := ps[0].(string) + " | " + ps[1].(string)
	if !strings.Contains(joined, "weights sum") || !strings.Contains(joined, "negative") {
		t.Fatalf("problems = %v", ps)
	}
}

func TestSimulateRefusesBadInput(t *testing.T) {
	h := simRouter(t)
	for name, body := range map[string]any{
		"unknown field": transferBody(map[string]any{"dry_run": true}),
		"no amount":     map[string]any{"transfer": map[string]any{"bank_code": "022"}},
		"bad bank code": map[string]any{"transfer": map[string]any{"amount": map[string]any{"value": "10.00", "currency": "IDR"}, "bank_code": "22"}},
		"unknown class": map[string]any{"transfer": map[string]any{"amount": map[string]any{"value": "10.00", "currency": "IDR"}, "bank_code": "022", "service_class": "gold"}},
		"zero amount":   map[string]any{"transfer": map[string]any{"amount": map[string]any{"value": "0.00", "currency": "IDR"}, "bank_code": "022"}},
		"bad currency":  map[string]any{"transfer": map[string]any{"amount": map[string]any{"value": "10.00", "currency": "XXX"}, "bank_code": "022"}},
	} {
		if code, m := simulate(t, h, authHdr, body); code != 400 || m["error"].(map[string]any)["code"] != "invalid_input" {
			t.Errorf("%s: %d %v", name, code, m)
		}
	}
}

// The route is an ops route: no token, no simulation.
func TestSimulateRequiresClientToken(t *testing.T) {
	if code, _ := simulate(t, simRouter(t), "", transferBody(nil)); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	if code, _ := simulate(t, simRouter(t), "Bearer nope", transferBody(nil)); code != 401 {
		t.Fatalf("bad token: %d", code)
	}
}
