// Package jobs holds iam-api's periodic jobs (spec/2026-12-05 TRD - IAM
// §6.4, §7.3):
//
//   - iam_membership_expiry, every minute: removes memberships past their
//     expiry from Postgres and from the logged-in users' access sets in
//     Redis (admin.Service.ExpireMemberships), each audited with actor
//     system.
//   - iam_audit_verify, every 10 minutes: re-checks iam.audit_log's hash
//     chain from the last row it verified (audit.Verify). The position is
//     kept in memory and starts from 0 at boot, so each process checks the
//     whole chain once and then only the new rows.
//
// Both run under worker.Runner: iam-api runs one replica today, but the
// lease makes it safe to run more (one leader per job across replicas).
package jobs

import (
	"context"
	"errors"
	"sync"
	"time"

	"fintech-ledger-playground/internal/iam/audit"
	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/worker"
)

// Job names, also the worker lease keys.
const (
	ExpiryJob = "iam_membership_expiry"
	VerifyJob = "iam_audit_verify"
)

// Default intervals (TRD §6.4, §7.3).
const (
	ExpiryEvery = time.Minute
	VerifyEvery = 10 * time.Minute
)

// Expirer is admin.Service.
type Expirer interface {
	ExpireMemberships(ctx context.Context) (removed, failed int, err error)
}

// Expiry runs one expiry pass and logs its iam.expiry event: success when
// it removed any, failure when the list couldn't be read or some removals
// failed (each of those has its own iam.change failure). A run that found
// nothing logs nothing.
func Expiry(e Expirer) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		log := logger.FromContext(ctx)
		start := time.Now()
		removed, failed, err := e.ExpireMemberships(ctx)
		ms := float64(time.Since(start).Microseconds()) / 1000
		switch {
		case err != nil && ctx.Err() != nil:
			return err // shutting down or lost the lease
		case err != nil:
			log.ErrorContext(ctx, "expired memberships not read", "event", "iam.expiry", "outcome", "failure",
				"reason", "pg_error", "error", err, "removed", removed, "duration_ms", ms)
			return err
		case failed > 0:
			log.ErrorContext(ctx, "some expired memberships not removed", "event", "iam.expiry", "outcome", "failure",
				"reason", "removals_failed", "removed", removed, "failed", failed, "duration_ms", ms)
			return errors.New("expiry: some removals failed")
		case removed > 0:
			log.InfoContext(ctx, "expired memberships removed", "event", "iam.expiry", "outcome", "success",
				"removed", removed, "duration_ms", ms)
		}
		return nil
	}
}

// Verifier re-checks the audit chain incrementally.
type Verifier struct {
	db   audit.DB
	mu   sync.Mutex
	last int64 // the last verified id; 0 at boot
}

func NewVerifier(db audit.DB) *Verifier { return &Verifier{db: db} }

// Last is the last id verified.
func (v *Verifier) Last() int64 {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.last
}

// Run verifies the rows after the last verified one and logs one
// iam.audit_verify event. On a break the position stays at the last good
// row, so every run reports the break again until it's dealt with (the
// iam-audit-chain-broken alert keeps firing).
func (v *Verifier) Run(ctx context.Context) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	log := logger.FromContext(ctx)
	start := time.Now()
	from := v.last
	last, err := audit.Verify(ctx, v.db, from)
	ms := float64(time.Since(start).Microseconds()) / 1000
	if last > v.last {
		v.last = last
	}
	var brk *audit.BreakError
	switch {
	case errors.As(err, &brk):
		log.ErrorContext(ctx, "audit chain broken", "event", "iam.audit_verify", "outcome", "failure",
			"reason", "chain_broken", "id", brk.ID, "break", brk.Reason, "from_id", from, "last_id", v.last, "duration_ms", ms)
		return err
	case err != nil && ctx.Err() != nil:
		return err
	case err != nil:
		log.WarnContext(ctx, "audit chain not verified", "event", "iam.audit_verify", "outcome", "failure",
			"reason", "pg_error", "error", err, "from_id", from, "last_id", v.last, "duration_ms", ms)
		return err
	}
	log.InfoContext(ctx, "audit chain verified", "event", "iam.audit_verify", "outcome", "success",
		"from_id", from, "last_id", v.last, "duration_ms", ms)
	return nil
}

// Jobs are iam-api's jobs for worker.NewRunner.
func Jobs(e Expirer, v *Verifier) []worker.Job {
	return []worker.Job{
		{Name: ExpiryJob, Interval: ExpiryEvery, Run: Expiry(e)},
		{Name: VerifyJob, Interval: VerifyEvery, Run: v.Run},
	}
}
