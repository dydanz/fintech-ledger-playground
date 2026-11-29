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
	JobOutboxRelay = "payout_outbox_relay"
	JobOutboxPurge = "payout_outbox_purge"
	JobDebitResume = "payout_debit_resume"
)

// Jobs are payout-adapter's leader jobs: the outbox relay and purge, and the
// resume of unsettled debits.
func Jobs(relay, purge, resume func(context.Context) error, outboxPoll, resumeEvery time.Duration) []worker.Job {
	return []worker.Job{
		{Name: JobOutboxRelay, Interval: outboxPoll, Run: relay},
		{Name: JobOutboxPurge, Interval: 10 * time.Minute, Run: purge},
		{Name: JobDebitResume, Interval: resumeEvery, Run: resume},
	}
}
