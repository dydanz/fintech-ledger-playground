package service

import (
	"context"
	"encoding/json"
	"time"

	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/repository"
	"fintech-ledger-playground/internal/moneyout/routing"
	"fintech-ledger-playground/internal/moneyout/transfer"
)

// change is one state transition, logged as transfer.state_change after its
// transaction commits.
type change struct {
	transferID string
	from, to   transfer.State
	version    int64
	attemptNo  int
	// SLI fields of a terminal change (O1.4): the age since the command was
	// received, the class, and whether the class's target was met (nil
	// without a target).
	terminal bool
	ageMs    int64
	class    string
	slaMet   *bool
	// reason is a FAILED transfer's result reason (P§2.4), so SLI-3 can
	// leave beneficiary refusals out from the logs alone.
	reason contract.Reason
	// cost and cheapest are a SUCCEEDED transfer's cost (the fee its bank
	// reported, else the succeeded attempt's expected cost) and the
	// expected cost of the cheapest route its decision v2 kept, for SLI-5
	// (orchestrator O3.1); nil when unknown.
	cost, cheapest *int64
}

func logChanges(ctx context.Context, cs []change) {
	log := logger.FromContext(ctx)
	for _, c := range cs {
		attrs := []any{"event", "transfer.state_change", "outcome", "success", "transfer_id", c.transferID,
			"from_state", string(c.from), "to_state", string(c.to), "version", c.version}
		if c.attemptNo > 0 {
			attrs = append(attrs, "attempt_no", c.attemptNo)
		}
		if c.terminal {
			attrs = append(attrs, "age_ms", c.ageMs, "service_class", c.class)
			if c.slaMet != nil {
				attrs = append(attrs, "sla_met", *c.slaMet)
			}
			if c.reason != "" {
				attrs = append(attrs, "result_reason", string(c.reason))
			}
			if c.cost != nil {
				attrs = append(attrs, "cost", *c.cost)
			}
			if c.cheapest != nil {
				attrs = append(attrs, "cheapest_cost", *c.cheapest)
			}
		}
		log.InfoContext(ctx, "transfer state changed", attrs...)
	}
}

// transition moves t to `to`, journaling eventType with payload p, and
// updates t.
func transition(ctx context.Context, tx *repository.Tx, t *repository.Transfer, to transfer.State, eventType string, at time.Time,
	p contract.JournalPayload) (change, error) {
	p.TransferID, p.FromState, p.ToState, p.CoreTransactionID = t.ID, string(t.State), string(to), t.CoreTransactionID
	ev, err := contract.NewEvent(eventType, contract.StreamTransfer, t.ID, t.Version+1, at, t.TraceID, p)
	if err != nil {
		return change{}, err
	}
	var v int64
	if to.Terminal() {
		v, err = tx.Finish(ctx, t.ID, t.State, t.Version, to, ev, at)
	} else {
		v, err = tx.Transition(ctx, t.ID, t.State, t.Version, to, ev)
	}
	if err != nil {
		return change{}, err
	}
	c := change{transferID: t.ID, from: t.State, to: to, version: v, attemptNo: p.AttemptNo}
	if to.Terminal() {
		age := at.Sub(t.CreatedAt)
		c.terminal, c.ageMs, c.class = true, age.Milliseconds(), t.ServiceClass
		if t.SLATargetMs != nil {
			met := age.Milliseconds() <= *t.SLATargetMs
			c.slaMet = &met
		}
		t.CompletedAt = &at
	}
	t.State, t.Version = to, v
	return c, nil
}

// finish moves t to SUCCEEDED or FAILED and, in the same transaction,
// writes the one result the core gets (T§3.3) and marks the core's
// acknowledgement pending (P§3.4a #4).
func finish(ctx context.Context, tx *repository.Tx, t *repository.Transfer, at time.Time, r contract.TransferResult) (change, error) {
	to, eventType := transfer.Succeeded, contract.EventTransferSucceeded
	if r.Status == contract.StatusFailed {
		to, eventType = transfer.Failed, contract.EventTransferFailed
	}
	r.TransferID, r.CompletedAt = t.ID, at
	detail, err := json.Marshal(r)
	if err != nil {
		return change{}, err
	}
	c, err := transition(ctx, tx, t, to, eventType, at, contract.JournalPayload{AttemptNo: r.Attempts, Detail: detail})
	if err != nil {
		return change{}, err
	}
	if to == transfer.Failed {
		c.reason = r.Reason
	}
	if to == transfer.Succeeded && r.Attempts > 0 {
		a, err := tx.GetAttempt(ctx, t.ID, r.Attempts)
		if err != nil {
			return change{}, err
		}
		c.cost, c.cheapest = CostOf(a, t.Currency), cheapestOf(t.Routing)
	}
	result, err := contract.NewEvent(eventType, contract.StreamTransfer, t.ID, t.Version, at, t.TraceID, r)
	if err != nil {
		return change{}, err
	}
	if err := tx.Enqueue(ctx, contract.TopicResults, result); err != nil {
		return change{}, err
	}
	return c, tx.SetCoreAckPending(ctx, t.ID)
}

// CostOf is what an attempt cost: the fee the bank reported in the
// transfer's currency (O3.2), else the route's expected cost; nil when
// neither is known (orchestrator O3.1).
func CostOf(a repository.Attempt, currency string) *int64 {
	if a.ActualFee != nil && a.FeeCurrency == currency {
		return a.ActualFee
	}
	return a.ExpectedCost
}

// cheapestOf is the lowest expected cost among a decision v2's candidates:
// the denominator of SLI-5 (T§3.1). nil for a decision v1 or unpriced
// candidates.
func cheapestOf(decision json.RawMessage) *int64 {
	var r routing.Result
	if json.Unmarshal(decision, &r) != nil {
		return nil
	}
	var low *int64
	for _, s := range r.Scores {
		if s.ExpectedCost != nil && (low == nil || *s.ExpectedCost < *low) {
			low = s.ExpectedCost
		}
	}
	return low
}
