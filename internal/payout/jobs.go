package payout

import (
	"context"
	"time"

	"fintech-ledger-playground/internal/worker"
)

// Job names. worker.Runner's leader lock is "ledger-worker:<name>" in the
// database it runs on, which payout-adapter shares with ledger-worker: the
// payout_ prefix keeps the two from contending for one lock.
const (
	JobOutboxRelay   = "payout_outbox_relay"
	JobOutboxPurge   = "payout_outbox_purge"
	JobDebitResume   = "payout_debit_resume"
	JobReleaseResume = "payout_release_resume"
	JobInFlight      = "payout_in_flight"
)

// Jobs are payout-adapter's leader jobs: the outbox relay and purge, the
// retries of unsettled debits and voids, and the money-in-flight check (S4).
func Jobs(relay, purge, resume, release, inFlight func(context.Context) error, outboxPoll, resumeEvery, inFlightEvery time.Duration) []worker.Job {
	return []worker.Job{
		{Name: JobOutboxRelay, Interval: outboxPoll, Run: relay},
		{Name: JobOutboxPurge, Interval: 10 * time.Minute, Run: purge},
		{Name: JobDebitResume, Interval: resumeEvery, Run: resume},
		{Name: JobReleaseResume, Interval: resumeEvery, Run: release},
		{Name: JobInFlight, Interval: inFlightEvery, Run: inFlight},
	}
}
