package health

import (
	"testing"
	"time"
)

// T§5.4's "succeeded but slower than the target": finals in buckets that
// start at or above the target, scaled by the share that succeeded.
func TestSlowSuccesses(t *testing.T) {
	var c Counts
	c.Succeeded, c.FailedDefinitive = 90, 10
	for range 60 {
		c.Final.Add(2 * time.Second) // bucket (1s, 2s]
	}
	for range 40 {
		c.Final.Add(45 * time.Second) // bucket (30s, 60s]
	}
	if got := slowSuccesses(c, 30*time.Second); got != 36 { // 40 × 90/100
		t.Fatalf("slow for 30s = %d, want 36", got)
	}
	if got := slowSuccesses(c, 40*time.Second); got != 0 { // the (30s, 60s] bucket doesn't start at 40s: not counted
		t.Fatalf("slow for 40s = %d, want 0 (an undercount, never an overcount)", got)
	}
	if got := slowSuccesses(c, 0); got != 0 {
		t.Fatalf("no target = %d", got)
	}
}
