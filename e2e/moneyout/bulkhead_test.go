//go:build e2e

package moneyout_test

import (
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// O5.3 (T§9.5, §14 #24, O1 baseline finding): bank D answers slowly (1.7 s
// at remit-single, inside its BMW_BANK_TIMEOUT 2s, so never UNKNOWN), and a
// transfer for bank A arrives while D's calls are out. A dispatcher run no
// longer waits for the whole batch: it stops waiting after
// MOM_DISPATCH_WAIT (200ms in the e2e stack), D's calls go on in their own
// pool, and the next run claims A's transfer at once. Before O5.3, A's
// transfer waited for D's calls to end. Bulkheads are in the dispatcher, so
// this holds in every routing mode. D is the slow one (amounts over
// BI-FAST's limit go only there) so bank A's numbers, which TestOrch_06
// judges, stay clean.
func TestOrch_07_HungBankDoesNotDelayOthers(t *testing.T) {
	clean(t)
	fault(t, "d", map[string]any{"match": map[string]any{"step": "remit-single"}, "action": "delay", "delay_ms": 1700, "times": 3})
	slow := make([]string, 3)
	for i := range slow {
		slow[i] = uuid.NewString()
		produce(t, command(t, slow[i], "300000000.00", "022")) // above BI-FAST's limit: only bank D
	}
	out := func() (n int, states []string) { // D's transfers with their call out
		for _, id := range slow {
			_, v := transferOf(t, id)
			if len(v.Attempts) > 0 && v.Attempts[0].BankMiddleware == "bank-middleware-d" && v.Transfer.State == "DISPATCHING" {
				n++
			}
			states = append(states, v.Transfer.State)
		}
		return n, states
	}
	for end := time.Now().Add(15 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if n, _ := out(); n == len(slow) {
			break
		}
		if time.Now().After(end) {
			_, states := out()
			t.Fatalf("D's transfers never all dispatched: %v", states)
		}
	}
	sent := time.Now()
	fast := uuid.NewString()
	produce(t, command(t, fast, "1000000.00", "022")) // instant: bank A first in every mode
	var claimed time.Duration
	for end := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		_, v := transferOf(t, fast)
		if len(v.Attempts) > 0 {
			if v.Attempts[0].BankMiddleware != "bank-middleware-a" {
				t.Fatalf("A's transfer went to %v", who(v))
			}
			claimed = v.Attempts[0].CreatedAt.Sub(v.Transfer.CreatedAt)
			break
		}
		if time.Now().After(end) {
			t.Fatalf("A's transfer never dispatched: %s", v.Transfer.State)
		}
	}
	n, states := out()
	t.Logf("A's transfer claimed %v after it was received (seen %v after it was sent); D's transfers %v",
		claimed.Round(time.Millisecond), time.Since(sent).Round(time.Millisecond), states)
	if claimed > 1200*time.Millisecond {
		t.Fatalf("A's transfer was claimed %v after it was received: it waited for bank D's slow calls", claimed)
	}
	if n == 0 {
		t.Fatalf("D's transfers %v already: the scenario didn't overlap D's slow calls", states)
	}
	var wg sync.WaitGroup
	for _, id := range append(slow, fast) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if v := wait(t, id, 40, "SUCCEEDED", "FAILED", "NEEDS_MANUAL_REVIEW"); v.Transfer.State != "SUCCEEDED" {
				t.Errorf("%s: %s %v", id, v.Transfer.State, who(v))
			}
		}()
	}
	wg.Wait()
}
