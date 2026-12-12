package routing_test

import (
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/routing"
)

// O5.3, T§9.5: a bank middleware's limits are read from routing.yaml, zero
// without them; a limits.timeout must be shorter than MOM_STALE_DISPATCH,
// or an attempt still in its call would be inquired as interrupted.
func TestCallLimits(t *testing.T) {
	file := strings.Replace(v2, "{name: bmw-c, rails: [BIFAST], declared_sla: {availability: 99.0, p95_final: 45s}}",
		"{name: bmw-c, rails: [BIFAST], declared_sla: {availability: 99.0, p95_final: 45s}, limits: {concurrency: 10, rate_per_s: 20, timeout: 15s}}", 1)
	c, err := routing.ParseMode([]byte(file), routing.Deps{StaleDispatch: time.Minute}, routing.ModeV2)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Config().CallLimits("bmw-c"); got != (routing.CallLimits{Concurrency: 10, RatePerS: 20, Timeout: 15 * time.Second}) {
		t.Fatalf("bmw-c limits %+v", got)
	}
	if got := c.Config().CallLimits("bmw-a"); got != (routing.CallLimits{}) {
		t.Fatalf("bmw-a has none: %+v", got)
	}
	for _, stale := range []time.Duration{15 * time.Second, 10 * time.Second} {
		_, err := routing.ParseMode([]byte(file), routing.Deps{StaleDispatch: stale}, routing.ModeV1)
		if err == nil || !strings.Contains(err.Error(), "limits.timeout 15s must be shorter than MOM_STALE_DISPATCH") {
			t.Errorf("MOM_STALE_DISPATCH %s: %v, want refused", stale, err)
		}
	}
	if _, err := routing.ParseMode([]byte(file), routing.Deps{}, routing.ModeV1); err != nil {
		t.Errorf("not checked without MOM_STALE_DISPATCH: %v", err)
	}
}
