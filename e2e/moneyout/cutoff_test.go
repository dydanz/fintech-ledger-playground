//go:build e2e

package moneyout_test

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"fintech-ledger-playground/internal/moneyout/contract"
)

// O5.5 (Q7, T§14 #23): a standard transfer (a deferrable class) received
// while SKNBI, its only rail here, is closed waits in ROUTED and goes out
// when the window opens, a minute or two later. The harness rewrites the
// mounted routing file (MOM_ROUTING_RELOAD 1s): SKNBI opens at the next
// whole minute at least 30 s away, and standard uses only SKNBI; the file
// is restored afterwards. Routing v1 has neither deferral nor class rails:
// the transfer goes over BI-FAST at once.
func TestOrch_08_StandardAfterCutoffWaitsForWindow(t *testing.T) {
	clean(t)
	wib := time.FixedZone("WIB", 7*60*60)
	now := time.Now().In(wib)
	opens := now.Truncate(time.Minute).Add(time.Minute)
	if opens.Sub(now) < 30*time.Second {
		opens = opens.Add(time.Minute)
	}
	if opens.Hour() == 23 && opens.Minute() >= 58 || opens.Day() != now.Day() {
		t.Skipf("at %s the window can't open before midnight (open must be before close)", now.Format("15:04:05"))
	}
	orig, err := os.ReadFile(e2eRouting)
	if err != nil {
		t.Fatal(err)
	}
	test := strings.Replace(strings.Replace(string(orig),
		"windows: {}", fmt.Sprintf("windows:\n  SKNBI: {open: %q, close: \"23:59\"}", opens.Format("15:04")), 1),
		"  standard:\n    rails: [SKNBI, BIFAST]", "  standard:\n    rails: [SKNBI]", 1)
	if !strings.Contains(test, "SKNBI: {open:") || !strings.Contains(test, "  standard:\n    rails: [SKNBI]\n") {
		t.Fatal("the e2e routing file's windows or standard class changed: update TestOrch_08")
	}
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

	id := uuid.NewString()
	cmd := command(t, id, "1000000.00", "022")
	var p contract.TransferRequested
	if err := cmd.DecodePayload(&p); err != nil {
		t.Fatal(err)
	}
	p.Origin = &contract.Origin{ClientID: "e2e-standard", ServiceClass: contract.ServiceClassStandard}
	if cmd, err = contract.NewEvent(cmd.EventType, cmd.StreamType, id, 1, time.Now(), cmd.TraceID, p); err != nil {
		t.Fatal(err)
	}
	produce(t, cmd)
	if routingMode != "active" { // routing v1 neither defers nor limits a class's rails: BI-FAST at once
		v := wait(t, id, 30, "SUCCEEDED", "FAILED", "NEEDS_MANUAL_REVIEW")
		if v.Transfer.State != "SUCCEEDED" || len(v.Attempts) != 1 || v.Attempts[0].Rail != "BIFAST" || time.Now().After(opens) {
			t.Fatalf("%s: %s %v, want SUCCEEDED through BIFAST before %s", routingMode, v.Transfer.State, who(v), opens.Format("15:04"))
		}
		return
	}
	v := wait(t, id, 30, "ROUTED")
	var r struct {
		Cutoff *struct {
			Wait    bool      `json:"wait"`
			OpensAt time.Time `json:"opens_at"`
		} `json:"cutoff"`
	}
	if err := json.Unmarshal(v.Transfer.Routing, &r); err != nil || r.Cutoff == nil || !r.Cutoff.Wait || !r.Cutoff.OpensAt.Equal(opens) {
		t.Fatalf("routing %s (%v), want a cut-off wait until %s", v.Transfer.Routing, err, opens.Format("15:04"))
	}
	for time.Until(opens) > time.Second { // closed: nothing is sent
		if _, v = transferOf(t, id); v.Transfer.State != "ROUTED" || len(v.Attempts) != 0 {
			t.Fatalf("before %s: %s %v, want ROUTED with no attempt", opens.Format("15:04"), v.Transfer.State, who(v))
		}
		time.Sleep(time.Second)
	}
	v = wait(t, id, 60, "SUCCEEDED", "FAILED", "NEEDS_MANUAL_REVIEW")
	if v.Transfer.State != "SUCCEEDED" || len(v.Attempts) != 1 || v.Attempts[0].Rail != "SKNBI" {
		t.Fatalf("after %s: %s %v, want SUCCEEDED through SKNBI", opens.Format("15:04"), v.Transfer.State, who(v))
	}
	oneResult(t, id, "SUCCEEDED")
}
