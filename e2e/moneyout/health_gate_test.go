//go:build e2e

package moneyout_test

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// withHealthThresholds rewrites the mounted routing file's health section
// so a few slow calls make a route degraded (the e2e file keeps min_calls
// at a million so the other tests' routing stays on the declared priors),
// and puts it back afterwards, with bank A's route state cleared: the
// restored min_calls would otherwise hold A degraded for good.
func withHealthThresholds(t *testing.T) {
	t.Helper()
	orig, err := stk.routing()
	if err != nil {
		t.Fatal(err)
	}
	test := strings.Replace(strings.Replace(string(orig),
		"min_calls: 1000000 ", "min_calls: 5       ", 1),
		"latency_above: 8s}", "latency_above: 1s}", 1)
	if test == string(orig) || !strings.Contains(test, "min_calls: 5 ") {
		t.Fatal("the e2e routing file's health section changed: update withHealthThresholds")
	}
	if err := stk.setRouting([]byte(test)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := stk.setRouting(orig); err != nil {
			t.Errorf("restore the routing file: %v", err)
		}
		out, err := stk.psql("money_out", "DELETE FROM route_health WHERE bank_middleware = 'bank-middleware-a' AND drained_by IS NULL")
		if err != nil {
			t.Errorf("reset bank A's route state: %v\n%s", err, out)
		}
		time.Sleep(1500 * time.Millisecond) // MOM_HEALTH_INTERVAL
	})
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
	// RTOL's change is a separate write, made in the same refresh as
	// BIFAST's but by whichever instance got there first. The instance that
	// answers here may have read the rows between that instance's two
	// writes, or lost the compare-and-set on RTOL; either way its view shows
	// RTOL as stored until its next refresh (snapshot.go: "seen next time").
	// So wait for it, as for BIFAST, rather than read it once: on PR #261's
	// compose run one instance wrote both 1.4 ms apart and the other still
	// answered RTOL healthy.
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(250 * time.Millisecond) {
		s, why := routeState(t, "bank-middleware-a/RTOL")
		if s == "degraded" && why == "bank_degraded" {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("A/RTOL %s %s, want degraded bank_degraded", s, why)
		}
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
