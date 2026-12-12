//go:build e2e

package moneyout_test

import (
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// e2eRouting is the routing file the e2e stack mounts (MOM_ROUTING_RELOAD 1s).
const e2eRouting = "../../deploy/e2e/money-out/routing.yaml"

// withHealthThresholds rewrites the mounted routing file's health section
// so a few slow calls make a route degraded (the e2e file keeps min_calls
// at a million so the other tests' routing stays on the declared priors),
// and puts it back afterwards, with bank A's route state cleared: the
// restored min_calls would otherwise hold A degraded for good.
func withHealthThresholds(t *testing.T) {
	t.Helper()
	orig, err := os.ReadFile(e2eRouting)
	if err != nil {
		t.Fatal(err)
	}
	test := strings.Replace(strings.Replace(string(orig),
		"min_calls: 1000000 ", "min_calls: 5       ", 1),
		"latency_above: 8s}", "latency_above: 1s}", 1)
	if test == string(orig) || !strings.Contains(test, "min_calls: 5 ") {
		t.Fatal("the e2e routing file's health section changed: update withHealthThresholds")
	}
	if err := os.WriteFile(e2eRouting, []byte(test), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.WriteFile(e2eRouting, orig, 0o644); err != nil {
			t.Errorf("restore %s: %v", e2eRouting, err)
		}
		time.Sleep(2500 * time.Millisecond) // MOM_ROUTING_RELOAD
		out, err := exec.Command("docker", "compose", "exec", "-T", "postgres", "psql", "-U", env("POSTGRES_USER", "auth"), "-d", "money_out",
			"-c", "DELETE FROM route_health WHERE bank_middleware = 'bank-middleware-a' AND drained_by IS NULL").CombinedOutput()
		if err != nil {
			t.Errorf("reset bank A's route state: %v\n%s", err, out)
		}
		time.Sleep(1500 * time.Millisecond) // MOM_HEALTH_INTERVAL
	})
	time.Sleep(2500 * time.Millisecond) // MOM_ROUTING_RELOAD
}

// routeState is GET /routes/health's state and reason for r.
func routeState(t *testing.T, r string) (string, string) {
	t.Helper()
	bmw, rail, _ := strings.Cut(r, "/")
	_, b := call(t, http.MethodGet, momURL+"/routes/health", opsTok, "", nil)
	list, _ := b["routes"].([]any)
	for _, e := range list {
		m := e.(map[string]any)
		if m["bank_middleware"] == bmw && m["rail"] == rail {
			s, _ := m["state"].(string)
			why, _ := m["state_reason"].(string)
			return s, why
		}
	}
	return "", ""
}

// O5.1 (T§5.3, §14 #17): bank A answers slowly, never failing, so its
// breaker stays closed. Once A/BIFAST's first-answer p95 is over
// degraded.latency_above with min_calls, it is degraded, its RTOL (no calls
// of its own) takes the bank's state (bank_degraded), and the engine v2's
// health_gate sends new transfers elsewhere, before any breaker opens.
// Routing v1 has no health gate: A still gets them.
func TestOrch_06_DegradedBankAvoidedBeforeBreaker(t *testing.T) {
	clean(t)
	withHealthThresholds(t)
	fault(t, "a", map[string]any{"match": map[string]any{"step": "transfer"}, "action": "delay", "delay_ms": 1500})
	var wg sync.WaitGroup
	for range 6 {
		id := uuid.NewString()
		produce(t, command(t, id, "1000000.00", "022"))
		wg.Add(1)
		go func() {
			defer wg.Done()
			if v := wait(t, id, 30, "SUCCEEDED", "FAILED"); len(v.Attempts) == 0 || v.Attempts[0].BankMiddleware != "bank-middleware-a" {
				t.Errorf("warm-up transfer %s: %v, want through A", id, who(v))
			}
		}()
	}
	wg.Wait()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(500 * time.Millisecond) {
		if s, why := routeState(t, "bank-middleware-a/BIFAST"); s == "degraded" && why == "high_latency" {
			break
		}
		if time.Now().After(end) {
			s, why := routeState(t, "bank-middleware-a/BIFAST")
			t.Fatalf("A/BIFAST never degraded: %s %s", s, why)
		}
	}
	if s, why := routeState(t, "bank-middleware-a/RTOL"); s != "degraded" || why != "bank_degraded" {
		t.Fatalf("A/RTOL %s %s, want degraded bank_degraded", s, why)
	}
	time.Sleep(1500 * time.Millisecond) // every instance's snapshot

	id := uuid.NewString()
	produce(t, command(t, id, "1000000.00", "022"))
	v := wait(t, id, 30, "SUCCEEDED", "FAILED")
	got := ""
	if len(v.Attempts) > 0 {
		got = v.Attempts[0].BankMiddleware
	}
	switch {
	case routingMode == "active" && (got == "" || got == "bank-middleware-a"):
		t.Fatalf("active: first attempt through %q, want another bank than the degraded A", got)
	case routingMode != "active" && got != "bank-middleware-a":
		t.Fatalf("%s: first attempt through %q, want A (routing v1 has no health gate)", routingMode, got)
	}
	if b := breaker(t, "bank-middleware-a", "BIFAST"); b["state"] != "CLOSED" {
		t.Fatalf("A's breaker %v: the gate should act before it opens", b["state"])
	}
}
