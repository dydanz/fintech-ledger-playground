//go:build e2e

package moneyout_test

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// routeHealthOf is GET /routes/health's entry for the route.
func routeHealthOf(t *testing.T, bmw, rail string) map[string]any {
	t.Helper()
	code, body := call(t, "GET", momURL+"/routes/health", opsTok, "", nil)
	if code != 200 {
		t.Fatalf("GET /routes/health: %d %v", code, body)
	}
	routes, _ := body["routes"].([]any)
	for _, r := range routes {
		if m, _ := r.(map[string]any); m["bank_middleware"] == bmw && m["rail"] == rail {
			return m
		}
	}
	t.Fatalf("no %s/%s in /routes/health", bmw, rail)
	return nil
}

// O5.6 (T§9.7, T§14 #22): when a route's daily quota is used up, new
// transfers go to the next route. The harness gives A's BI-FAST a quota of
// one more transfer than it has carried today (MOM_ROUTING_RELOAD 1s); the
// file is restored afterwards. The first transfer goes to A and uses it up;
// GET /routes/health shows the quota and today's count; the second goes to
// C: in active mode the router's route_quota drops A, and in routing v1
// (no route_quota) the dispatcher's claim refuses it.
func TestOrch_09_QuotaExhaustedMovesTraffic(t *testing.T) {
	clean(t)
	used, err := strconv.ParseInt(psql(t, "money_out", `SELECT coalesce(sum(count), 0) FROM route_usage_daily
		WHERE bank_middleware = 'bank-middleware-a' AND rail = 'BIFAST' AND business_date = (now() AT TIME ZONE 'Asia/Jakarta')::date`), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	orig, err := os.ReadFile(e2eRouting)
	if err != nil {
		t.Fatal(err)
	}
	const a = "    declared_sla: {availability: 99.5, p95_final: 10s}              # e2e: A first\n"
	if !strings.Contains(string(orig), a) {
		t.Fatal("the e2e routing file's bank-middleware-a changed: update TestOrch_09")
	}
	test := strings.Replace(string(orig), a, a+fmt.Sprintf("    quota: {BIFAST: {daily_count: %d}}\n", used+1), 1)
	if err := os.WriteFile(e2eRouting, []byte(test), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.WriteFile(e2eRouting, orig, 0o644); err != nil {
			t.Errorf("restore %s: %v", e2eRouting, err)
		}
		time.Sleep(2500 * time.Millisecond) // MOM_ROUTING_RELOAD
	})
	time.Sleep(2500 * time.Millisecond) // MOM_ROUTING_RELOAD

	_, v := send(t, "1000000.00", "022", 30, "SUCCEEDED", "FAILED", "NEEDS_MANUAL_REVIEW")
	if v.Transfer.State != "SUCCEEDED" || len(v.Attempts) != 1 || v.Attempts[0].BankMiddleware != "bank-middleware-a" {
		t.Fatalf("first: %s %v, want SUCCEEDED on A (one left in its quota)", v.Transfer.State, who(v))
	}
	deadline := time.Now().Add(10 * time.Second) // MOM_HEALTH_INTERVAL 1s
	for {
		h := routeHealthOf(t, "bank-middleware-a", "BIFAST")
		q, _ := h["quota"].(map[string]any)
		u, _ := h["usage"].(map[string]any)
		today, _ := u["today"].(map[string]any)
		if q["daily_count"] == float64(used+1) && today["count"] == float64(used+1) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("/routes/health for A/BIFAST: quota %v, usage %v; want %d of %d", q, u, used+1, used+1)
		}
		time.Sleep(500 * time.Millisecond)
	}

	_, v = send(t, "1000000.00", "022", 30, "SUCCEEDED", "FAILED", "NEEDS_MANUAL_REVIEW")
	if v.Transfer.State != "SUCCEEDED" || len(v.Attempts) != 1 || v.Attempts[0].BankMiddleware != "bank-middleware-c" {
		t.Fatalf("second: %s %v, want SUCCEEDED on C (A's quota used up)", v.Transfer.State, who(v))
	}
	type decision struct {
		BankMiddleware string `json:"bank_middleware"`
		Rail, Rule     string
		Reason         string
		Kept           bool
	}
	var r struct{ Decisions []decision }
	if err := json.Unmarshal(v.Transfer.Routing, &r); err != nil {
		t.Fatal(err)
	}
	dropped := slices.ContainsFunc(r.Decisions, func(d decision) bool {
		return d.BankMiddleware == "bank-middleware-a" && d.Rail == "BIFAST" && d.Rule == "route_quota" && !d.Kept && d.Reason == "quota_exhausted"
	})
	if routingMode == "active" && !dropped {
		t.Fatalf("active: no route_quota drop for A/BIFAST in %s", v.Transfer.Routing)
	}
	if routingMode != "active" && dropped {
		t.Fatalf("%s: routing v1 has no route_quota, yet %s", routingMode, v.Transfer.Routing)
	}
	if n := psql(t, "money_out", `SELECT coalesce(sum(count), 0) FROM route_usage_daily
		WHERE bank_middleware = 'bank-middleware-a' AND rail = 'BIFAST' AND business_date = (now() AT TIME ZONE 'Asia/Jakarta')::date`); n != strconv.FormatInt(used+1, 10) {
		t.Fatalf("A/BIFAST counted %s today, want the quota %d", n, used+1)
	}
}
