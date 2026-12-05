package payout_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/payout"
)

// worker.Runner's leader lock is "ledger-worker:<job>" in the database it
// runs on, and payout-adapter shares the core database with ledger-worker
// (outbox_relay, outbox_purge, sweeper, ...). A shared name would make the
// two binaries take turns at one lock, so each job is named payout_*.
func TestJobNamesDontCollideWithLedgerWorker(t *testing.T) {
	noop := func(context.Context) error { return nil }
	jobs := payout.Jobs(noop, noop, noop, noop, noop, time.Second, time.Second, time.Minute)
	if len(jobs) != 5 {
		t.Fatalf("jobs = %d", len(jobs))
	}
	ledgerWorker := map[string]bool{"archiver": true, "outbox_relay": true, "outbox_purge": true, "sweeper": true,
		"idempotency_purge": true, "reconciler": true, "partitions": true}
	seen := map[string]bool{}
	for _, j := range jobs {
		if !strings.HasPrefix(j.Name, "payout_") || ledgerWorker[j.Name] || seen[j.Name] || j.Interval <= 0 || j.Run == nil {
			t.Errorf("job %+v", j)
		}
		seen[j.Name] = true
	}
}

// S4: the money-in-flight check runs as its own leader job, at its own interval.
func TestInFlightJob(t *testing.T) {
	noop := func(context.Context) error { return nil }
	for _, j := range payout.Jobs(noop, noop, noop, noop, noop, time.Second, time.Second, time.Minute) {
		if j.Name == payout.JobInFlight {
			if j.Name != "payout_in_flight" || j.Interval != time.Minute {
				t.Fatalf("job %+v", j)
			}
			return
		}
	}
	t.Fatal("no payout_in_flight job")
}
