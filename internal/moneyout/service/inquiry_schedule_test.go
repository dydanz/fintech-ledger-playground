//go:build integration

package service_test

import (
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/repository"
	"fintech-ledger-playground/internal/moneyout/service"
	"fintech-ledger-playground/internal/moneyout/transfer"
)

// scheduleRoutes gives the instant class an inquiry schedule (O5.4).
var scheduleRoutes = strings.Replace(rerouteRoutes, "target_p95: 60s, deadline: 15m, weights: {risk: 1}}",
	"target_p95: 60s, deadline: 15m, weights: {risk: 1}, inquiry: [200ms, 400ms, 800ms]}", 1)

// sinceAnswer is when the attempt's next inquiry is due, from its first
// answer.
func sinceAnswer(t *testing.T, a repository.Attempt) time.Duration {
	t.Helper()
	if a.FirstAnswerAt == nil || a.NextInquiryAt == nil {
		t.Fatalf("attempt %d: first answer %v, next inquiry %v", a.AttemptNo, a.FirstAnswerAt, a.NextInquiryAt)
	}
	return a.NextInquiryAt.Sub(*a.FirstAnswerAt)
}

// O5.4, T§9.3: an instant transfer's pending attempt is inquired on its
// class's schedule (200ms, 400ms, 800ms, then every 800ms), counted from
// the first answer, instead of every MOM_INQUIRY_INTERVAL (20 ms here). The
// bank's final answer still ends it.
func TestInquirySchedule(t *testing.T) {
	for _, mode := range []service.RoutingMode{service.RoutingActive, service.RoutingV1} {
		t.Run(string(mode), func(t *testing.T) {
			e := newDispatchEnv(t, dopts{routes: scheduleRoutes, mode: mode, health: &liveHealth{}})
			e.banks["bmw-a"].answers = []contract.BankResult{accepted}
			e.banks["bmw-a"].inquiry = processing
			id := e.receiveAt("022", "750965.00")
			e.drive(id, transfer.Accepted)
			a := e.attempts(id)[0]
			if got := sinceAnswer(t, a); got != 200*time.Millisecond {
				t.Fatalf("first inquiry due %s after the answer, want 200ms", got)
			}
			for i, want := range []time.Duration{600, 1400, 2200, 3000} {
				time.Sleep(time.Until(*a.NextInquiryAt) + 30*time.Millisecond)
				if err := e.dispatch.RunInquiries(e.ctx); err != nil {
					t.Fatal(err)
				}
				a = e.attempts(id)[0]
				if got := sinceAnswer(t, a); got != want*time.Millisecond {
					t.Fatalf("after inquiry %d: next due %s after the answer, want %s", i+1, got, want*time.Millisecond)
				}
			}
			e.banks["bmw-a"].mu.Lock()
			asked := e.banks["bmw-a"].inquiries
			e.banks["bmw-a"].inquiry = succeeded
			e.banks["bmw-a"].mu.Unlock()
			if asked != 4 {
				t.Fatalf("bmw-a inquired %d times, want 4", asked)
			}
			e.drive(id, transfer.Succeeded)
		})
	}
}

// O5.4: without a schedule (a class that has none, or a version 1 file
// with no classes), the next inquiry is MOM_INQUIRY_INTERVAL (20 ms here)
// after each answer, as before.
func TestInquiryDefaultUnchanged(t *testing.T) {
	for name, o := range map[string]dopts{
		"class without inquiry": {routes: rerouteRoutes, mode: service.RoutingActive, health: &liveHealth{}},
		"version 1":             {},
	} {
		t.Run(name, func(t *testing.T) {
			e := newDispatchEnv(t, o)
			e.banks["bmw-a"].answers = []contract.BankResult{accepted}
			e.banks["bmw-a"].inquiry = processing
			id := e.receiveAt("022", "750965.00")
			e.drive(id, transfer.Accepted)
			a := e.attempts(id)[0]
			if got := sinceAnswer(t, a); got != 20*time.Millisecond {
				t.Fatalf("first inquiry due %s after the answer, want MOM_INQUIRY_INTERVAL 20ms", got)
			}
			for range 3 {
				prev := *a.NextInquiryAt
				time.Sleep(time.Until(prev) + 10*time.Millisecond)
				before := time.Now()
				if err := e.dispatch.RunInquiries(e.ctx); err != nil {
					t.Fatal(err)
				}
				a = e.attempts(id)[0]
				if gap := a.NextInquiryAt.Sub(before); gap < 20*time.Millisecond || gap > 200*time.Millisecond {
					t.Fatalf("next inquiry %s after this one, want about MOM_INQUIRY_INTERVAL", gap)
				}
			}
		})
	}
}
