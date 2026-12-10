package health

import (
	"context"
	"time"

	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/moneyout/repository"
)

// Retention is how long route_stats rows are kept (T§10.1).
const Retention = 30 * 24 * time.Hour

// Job is the leader job route_stats (T§5.1): it folds attempt changes into
// route_stats, and purges rows older than Retention about once an hour.
type Job struct {
	store     *repository.Store
	batch     int
	maxRounds int
	purgeIn   time.Duration
	now       func() time.Time
	lastPurge time.Time
}

func NewJob(store *repository.Store) *Job {
	return &Job{store: store, batch: 1000, maxRounds: 20, purgeIn: time.Hour, now: time.Now}
}

// Run folds in batches until there's nothing left (or maxRounds batches, so
// one run stays short), then purges if due. Each batch is one transaction:
// the counts and the attempts' stats_folded commit together.
func (j *Job) Run(ctx context.Context) error {
	log := logger.FromContext(ctx)
	for range j.maxRounds {
		n, err := j.foldBatch(ctx)
		if err != nil {
			if ctx.Err() == nil {
				log.ErrorContext(ctx, "route stats not folded", "event", "transfer.route_stats", "outcome", "failure",
					"reason", "pg_error", "step", "fold", "error", err)
			}
			return err
		}
		if n < j.batch {
			break
		}
	}
	if now := j.now(); now.Sub(j.lastPurge) >= j.purgeIn {
		deleted, err := j.store.PurgeRouteStats(ctx, now.Add(-Retention))
		if err != nil {
			if ctx.Err() == nil {
				log.ErrorContext(ctx, "route stats not purged", "event", "transfer.route_stats", "outcome", "failure",
					"reason", "pg_error", "step", "purge", "error", err)
			}
			return err
		}
		j.lastPurge = now
		if deleted > 0 {
			log.InfoContext(ctx, "old route stats purged", "event", "transfer.route_stats", "outcome", "success",
				"step", "purge", "deleted", deleted)
		}
	}
	return nil
}

func (j *Job) foldBatch(ctx context.Context) (int, error) {
	var n int
	err := j.store.InTx(ctx, func(tx *repository.Tx) error {
		as, err := tx.ClaimUnfolded(ctx, j.batch)
		if err != nil {
			return err
		}
		n = len(as)
		deltas, marks := Fold(as)
		rows := make([]repository.RouteStatsRow, 0, len(deltas))
		for k, c := range deltas {
			rows = append(rows, repository.RouteStatsRow{BankMiddleware: k.BankMiddleware, Rail: k.Rail, Minute: k.Minute,
				Calls: c.Calls, Succeeded: c.Succeeded, FailedDefinitive: c.FailedDefinitive, FailedCounted: c.FailedCounted,
				Unknown: c.Unknown, FirstAnswerHist: c.FirstAnswer[:], FinalHist: c.Final[:]})
		}
		if err := tx.AddRouteStats(ctx, rows); err != nil {
			return err
		}
		return tx.MarkFolded(ctx, marks)
	})
	return n, err
}
