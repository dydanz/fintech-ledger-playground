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

	"github.com/google/uuid"

	"fintech-ledger-playground/internal/moneyout/contract"
)

// route runs `money-out-middleware route drain|undrain` on r (e.g.
// bank-middleware-a/BIFAST) the way the RUNBOOK does (§3a).
func route(t *testing.T, verb, r, reason string) {
	t.Helper()
	out, err := exec.Command("docker", "compose", "run", "--rm", "--no-deps", "-T", "money-out-middleware", "route", verb,
		r, "--by", "e2e-operator", "--reason", reason).CombinedOutput()
	if err != nil || !strings.Contains(string(out), r+" "+verb+"ed (changed: true)") {
		t.Fatalf("route %s %s: %v\n%s", verb, r, err, out)
	}
}

// undrainOnFailure undrains r when t fails halfway, so the next tests
// don't run with it drained.
func undrainOnFailure(t *testing.T, r string) {
	t.Cleanup(func() {
		if t.Failed() {
			_ = exec.Command("docker", "compose", "run", "--rm", "--no-deps", "-T", "money-out-middleware", "route", "undrain",
				r, "--by", "e2e-cleanup", "--reason", "e2e cleanup after a failure").Run()
			waitDrained(t, r, false)
		}
	})
}

// waitDrained waits until GET /routes/health shows r drained (or not),
// then a little more than one health interval, so every instance's
// snapshot has read the change (MOM_HEALTH_INTERVAL, 1s in the e2e stack).
func waitDrained(t *testing.T, r string, drained bool) {
	t.Helper()
	bmw, rail, _ := strings.Cut(r, "/")
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		_, b := call(t, http.MethodGet, momURL+"/routes/health", opsTok, "", nil)
		list, _ := b["routes"].([]any)
		for _, e := range list {
			m := e.(map[string]any)
			if m["bank_middleware"] == bmw && m["rail"] == rail && m["drained"] == drained {
				time.Sleep(1500 * time.Millisecond)
				return
			}
		}
		if time.Now().After(end) {
			t.Fatalf("%s never showed drained=%v: %v", r, drained, list)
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
	undrainOnFailure(t, "bank-middleware-a/BIFAST")

	route(t, "drain", "bank-middleware-a/BIFAST", "e2e: bank maintenance announced")
	waitDrained(t, "bank-middleware-a/BIFAST", true)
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

	route(t, "undrain", "bank-middleware-a/BIFAST", "e2e: bank maintenance over")
	waitDrained(t, "bank-middleware-a/BIFAST", false)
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

// O2.4 (orchestrator T§8.4): A accepts the transfer, stays pending, then
// rejects it (status 06: BANK_REJECTED, retry elsewhere). While it's
// pending, an operator drains C, the stored second route. In active mode the
// failover ranks the routes not yet tried again, with the health of now: C
// is dropped (drained), so D takes it; the new ranking is on the transfer's
// reroutes. In v1 and shadow mode the stored list acts, as before O2.4: C,
// drained after routing, still gets the failover.
func TestOrch_02_FailoverGoesToBestRouteNow(t *testing.T) {
	clean(t)
	undrainOnFailure(t, "bank-middleware-c/BIFAST")
	// 14 pending status replies at MOM_INQUIRY_INTERVAL (500ms): about 7 s
	// to drain C, within MOM_INQUIRY_FOR (10 s).
	fault(t, "a", map[string]any{"match": map[string]any{"step": "transfer"}, "action": "pending_then_fail", "polls": 14, "code": "06"})
	id := uuid.NewString()
	produce(t, command(t, id, "1000000.00", "022"))
	v := wait(t, id, 15, "ACCEPTED", "PROCESSING")
	if !slices.Equal(who(v), []string{"a:" + v.Attempts[0].Status}) {
		t.Fatalf("before the drain: %v", who(v))
	}
	route(t, "drain", "bank-middleware-c/BIFAST", "e2e: C's maintenance announced mid-transfer")
	waitDrained(t, "bank-middleware-c/BIFAST", true)
	if _, v = transferOf(t, id); v.Transfer.State != "ACCEPTED" && v.Transfer.State != "PROCESSING" {
		t.Fatalf("A answered before C's drain was visible (%s, %v): the scenario needs more pending polls", v.Transfer.State, who(v))
	}

	v = wait(t, id, 30, "SUCCEEDED", "FAILED", "NEEDS_MANUAL_REVIEW")
	want := []string{"a:FAILED", "c:SUCCEEDED"}
	if routingMode == "active" {
		want = []string{"a:FAILED", "d:SUCCEEDED"}
	}
	if !slices.Equal(who(v), want) || v.Attempts[0].Reason != "BANK_REJECTED" {
		t.Fatalf("%s mode: attempts %v (first %s), want %v", routingMode, who(v), v.Attempts[0].Reason, want)
	}
	oneResult(t, id, "SUCCEEDED")
	type decision struct {
		BankMiddleware string `json:"bank_middleware"`
		Rail, Rule     string
		Reason         string
		Kept           bool
	}
	var rr []struct {
		AfterAttempt int `json:"after_attempt"`
		Routing      struct {
			Candidates []struct {
				BankMiddleware string `json:"bank_middleware"`
				Rail           string
			}
			Decisions []decision
		}
	}
	_ = json.Unmarshal(v.Transfer.Reroutes, &rr)
	if routingMode != "active" {
		if len(rr) != 0 {
			t.Fatalf("%s mode rerouted: %s", routingMode, v.Transfer.Reroutes)
		}
	} else {
		if len(rr) != 1 || rr[0].AfterAttempt != 1 || len(rr[0].Routing.Candidates) == 0 || rr[0].Routing.Candidates[0].BankMiddleware != "bank-middleware-d" {
			t.Fatalf("reroutes = %s", v.Transfer.Reroutes)
		}
		for _, want := range []decision{
			{BankMiddleware: "bank-middleware-a", Rail: "BIFAST", Rule: "already_tried", Reason: "attempted"},
			{BankMiddleware: "bank-middleware-c", Rail: "BIFAST", Rule: "route_drained", Reason: "drained"},
		} {
			if !slices.Contains(rr[0].Routing.Decisions, want) {
				t.Fatalf("no %+v in reroutes %s", want, v.Transfer.Reroutes)
			}
		}
	}

	route(t, "undrain", "bank-middleware-c/BIFAST", "e2e: C's maintenance over")
	waitDrained(t, "bank-middleware-c/BIFAST", false)
}

// O3.1 (orchestrator T§6.2): with routes equally healthy, the cheaper one
// gets the transfer. The e2e routing.yaml prices D's SKNBI at 1,000 and
// every BIFAST route at 2,500; the standard class weighs cost at 0.5. A
// standard transfer goes to D/SKNBI in active mode, although A/BIFAST
// leads on risk and speed; an instant one, which weighs cost at 0.1 and
// can't use SKNBI, stays on A. Routing v1 has no cost: A in v1 and shadow.
// Every attempt records the route's expected cost either way.
func TestOrch_03_CheaperHealthyRouteWins(t *testing.T) {
	clean(t)
	id := uuid.NewString()
	cmd := command(t, id, "1000000.00", "022")
	var p contract.TransferRequested
	if err := cmd.DecodePayload(&p); err != nil {
		t.Fatal(err)
	}
	p.Origin = &contract.Origin{ClientID: "e2e", ServiceClass: "standard"}
	cmd, err := contract.NewEvent(cmd.EventType, cmd.StreamType, id, 1, time.Now(), cmd.TraceID, p)
	if err != nil {
		t.Fatal(err)
	}
	produce(t, cmd)
	v := wait(t, id, 30, "SUCCEEDED", "FAILED")
	want, cost := "d:SUCCEEDED", int64(1000)
	if routingMode != "active" {
		want, cost = "a:SUCCEEDED", 2500
	}
	if w := who(v); len(w) != 1 || w[0] != want || v.Attempts[0].Rail != map[bool]string{true: "SKNBI", false: "BIFAST"}[routingMode == "active"] {
		t.Fatalf("standard transfer in %s mode: %v (%s), want %s", routingMode, w, v.Attempts[0].Rail, want)
	}
	if ec := v.Attempts[0].ExpectedCost; ec == nil || *ec != cost {
		t.Fatalf("expected_cost %v, want %d", ec, cost)
	}
	if routingMode == "active" {
		var r struct {
			Scores []struct {
				BankMiddleware string             `json:"bank_middleware"`
				Rail           string             `json:"rail"`
				ExpectedCost   *int64             `json:"expected_cost"`
				Components     map[string]float64 `json:"components"`
			} `json:"scores"`
		}
		_ = json.Unmarshal(v.Transfer.Routing, &r)
		if len(r.Scores) < 2 || r.Scores[0].Rail != "SKNBI" || r.Scores[0].Components["cost"] != 1 || r.Scores[1].ExpectedCost == nil ||
			*r.Scores[1].ExpectedCost != 2500 || r.Scores[1].Components["cost"] != 0 {
			t.Fatalf("decision scores = %s", v.Transfer.Routing)
		}
	}
	_, inst := send(t, "1000000.00", "022", 30, "SUCCEEDED", "FAILED")
	if w := who(inst); len(w) != 1 || w[0] != "a:SUCCEEDED" || inst.Attempts[0].ExpectedCost == nil || *inst.Attempts[0].ExpectedCost != 2500 {
		t.Fatalf("instant transfer: %v, expected_cost %v", w, inst.Attempts[0].ExpectedCost)
	}
}

// O3.3 (orchestrator T§6.3): bank C's simulator charges fee_amt 2,500 on
// top of the amount and states it in ACK-2; bank-middleware-c reports it as
// the result's fee, and MOM records it as the attempt's actual_fee. Banks
// A, B and D state no fee: their attempts keep only the expected cost.
func TestOrch_10_BankCFeeRecorded(t *testing.T) {
	clean(t)
	for _, c := range []struct {
		name, amount, bank string
		prep               func()
		bmw                string
		fee                *int64
	}{
		{"A", "1000000.00", "022", nil, "bank-middleware-a", nil},
		{"B", "1000000.00", "014", nil, "bank-middleware-b", nil},
		{"C", "1000000.00", "022", func() { toC(t) }, "bank-middleware-c", ptr(int64(2500))},
		{"D", "300000000.00", "008", nil, "bank-middleware-d", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			clean(t)
			if c.prep != nil {
				c.prep()
			}
			_, v := send(t, c.amount, c.bank, 40, "SUCCEEDED", "FAILED", "NEEDS_MANUAL_REVIEW")
			last := v.Attempts[len(v.Attempts)-1]
			if v.Transfer.State != "SUCCEEDED" || last.BankMiddleware != c.bmw {
				t.Fatalf("%s: %s, attempts %v", c.name, v.Transfer.State, who(v))
			}
			switch {
			case c.fee == nil && (last.ActualFee != nil || last.FeeCurrency != ""):
				t.Fatalf("%s reported a fee: %d %s", c.bmw, *last.ActualFee, last.FeeCurrency)
			case c.fee != nil && (last.ActualFee == nil || *last.ActualFee != *c.fee || last.FeeCurrency != "IDR"):
				t.Fatalf("%s actual_fee = %v %q, want %d IDR", c.bmw, last.ActualFee, last.FeeCurrency, *c.fee)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }
