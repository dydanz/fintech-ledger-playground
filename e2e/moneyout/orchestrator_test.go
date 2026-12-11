//go:build e2e

package moneyout_test

import (
	"encoding/json"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/contract"
)

// route runs `money-out-middleware route drain|undrain` the way the RUNBOOK
// does (§3a).
func route(t *testing.T, verb, reason string) {
	t.Helper()
	out, err := exec.Command("docker", "compose", "run", "--rm", "--no-deps", "-T", "money-out-middleware", "route", verb,
		"bank-middleware-a/BIFAST", "--by", "e2e-operator", "--reason", reason).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "bank-middleware-a/BIFAST "+verb+"ed (changed: true)") {
		t.Fatalf("route %s: %v\n%s", verb, err, out)
	}
}

// waitDrained waits until GET /routes/health shows A/BIFAST drained (or
// not), then one more health interval, so every instance's snapshot has
// read the change (MOM_HEALTH_INTERVAL, 10s by default).
func waitDrained(t *testing.T, drained bool) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(500 * time.Millisecond) {
		_, b := call(t, http.MethodGet, momURL+"/routes/health", opsTok, "", nil)
		list, _ := b["routes"].([]any)
		for _, e := range list {
			m := e.(map[string]any)
			if m["bank_middleware"] == "bank-middleware-a" && m["rail"] == "BIFAST" && m["drained"] == drained {
				time.Sleep(11 * time.Second)
				return
			}
		}
		if time.Now().After(end) {
			t.Fatalf("A/BIFAST never showed drained=%v: %v", drained, list)
		}
	}
}

// O2.2 (orchestrator T§8.2, RUNBOOK §3a): an operator drains a route, and
// new transfers skip it, with the drop recorded on the decision; undrained,
// it takes transfers again. Both changes are journaled with the operator
// (counted from this test's start: the suite reads the journal from a
// minute before it began).
func TestOrch_01_DrainedRouteGetsNoNewTransfers(t *testing.T) {
	clean(t)
	start := time.Now()
	t.Cleanup(func() { // a failure halfway must not leave A drained for the next tests
		if t.Failed() {
			_ = exec.Command("docker", "compose", "run", "--rm", "--no-deps", "-T", "money-out-middleware", "route", "undrain",
				"bank-middleware-a/BIFAST", "--by", "e2e-cleanup", "--reason", "e2e cleanup after a failure").Run()
			waitDrained(t, false)
		}
	})

	route(t, "drain", "e2e: bank maintenance announced")
	waitDrained(t, true)
	_, v := send(t, "1000000.00", "022", 30, "SUCCEEDED", "FAILED")
	if w := who(v); len(w) == 0 || strings.HasPrefix(w[0], "a:") {
		t.Fatalf("with A drained: %v", w)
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
		return d.BankMiddleware == "bank-middleware-a" && d.Rail == "BIFAST" && d.Rule == "route_drained" && !d.Kept && d.Reason == "drained"
	})
	if !dropped {
		t.Fatalf("no route_drained drop for A/BIFAST in %s", v.Transfer.Routing)
	}

	route(t, "undrain", "e2e: bank maintenance over")
	waitDrained(t, false)
	_, v = send(t, "1000000.00", "022", 30, "SUCCEEDED", "FAILED")
	if !slices.Equal(who(v), []string{"a:SUCCEEDED"}) {
		t.Fatalf("with A undrained: %v", who(v))
	}

	changes := 0
	for _, e := range events(t, contract.TopicJournal, "bank-middleware-a/BIFAST") {
		var p struct{ Actor string }
		if e.EventType == contract.EventRouteHealthChanged && !e.OccurredAt.Before(start) && json.Unmarshal(e.Payload, &p) == nil && p.Actor == "e2e-operator" {
			changes++
		}
	}
	if changes != 2 {
		t.Fatalf("RouteHealthChanged events by e2e-operator = %d, want 2", changes)
	}
}
