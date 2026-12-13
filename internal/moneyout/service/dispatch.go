package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"time"

	"github.com/google/uuid"

	"fintech-ledger-playground/internal/ledger"
	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/moneyout/bmwclient"
	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/health"
	"fintech-ledger-playground/internal/moneyout/repository"
	"fintech-ledger-playground/internal/moneyout/routing"
	"fintech-ledger-playground/internal/moneyout/transfer"
)

// BankClient is the signed call to a bank middleware (bmwclient.Client).
type BankClient interface {
	Transfer(ctx context.Context, bmw string, req contract.TransferRequest) bmwclient.Outcome
	Inquire(ctx context.Context, bmw string, q contract.StatusInquiry) bmwclient.Outcome
}

type DispatchConfig struct {
	InquiryInterval time.Duration // between status inquiries of an open attempt (P§3.3)
	InquiryFor      time.Duration // after this, still not final: NEEDS_MANUAL_REVIEW
	StaleDispatch   time.Duration // a DISPATCHING attempt this old was interrupted: inquire it
	RetryBase       time.Duration // same-node retry backoff: base × 2^n, with jitter
	RetryMax        time.Duration
	Concurrency     int // calls in flight per bank middleware without its own limits.concurrency (O5.3)
	Batch           int
	DeferRecheck    time.Duration // a deferred transfer looks for a route again this often (MOM_DEFER_RECHECK, O4.3)
	// RunWait is how long a dispatcher or inquiries run waits for its calls
	// (MOM_DISPATCH_WAIT, O5.3); the rest finish in the background. 0: it
	// waits for all of them.
	RunWait time.Duration
	// PoolPatience is how long after it was received a transfer waits for
	// its best route's full pool (MOM_POOL_PATIENCE, O6.2); after that, in
	// active mode, it takes the next route with room. 0: no limit but the
	// class's target and the deadline.
	PoolPatience time.Duration
}

// Dispatch sends attempts, inquires open ones and applies bank events
// (P§3.2, §3.3; spec/money-out TRD §6.2, §6.3). Every answer, whichever way
// it came, goes through apply, under the transfer's row lock.
type Dispatch struct {
	store  *repository.Store
	routes RouteSource
	bank   BankClient
	cfg    DispatchConfig
	now    func() time.Time
	brk    *Breakers // nil: no breakers (every candidate allowed)
	mode   RoutingMode
	pools  *pools // per bank middleware: calls in flight and rate (O5.3)
	quotas *quotaLog
}

// WithMode sets MOM_ROUTING_MODE (v1 by default). In active mode a failover
// re-scores the routes not yet tried (orchestrator O2.4).
func (d *Dispatch) WithMode(m RoutingMode) *Dispatch { d.mode = m; return d }

// WithBreakers makes each new attempt ask the breaker of its candidate, and
// each answer count for it (M4.3).
func (d *Dispatch) WithBreakers(b *Breakers) *Dispatch { d.brk = b; return d }

// WithClock replaces the dispatcher's clock (time.Now): tests that need a
// rail window to open move it (O5.5).
func (d *Dispatch) WithClock(now func() time.Time) *Dispatch { d.now = now; return d }

func NewDispatch(store *repository.Store, routes RouteSource, bank BankClient, cfg DispatchConfig) *Dispatch {
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 16
	}
	if cfg.Batch <= 0 {
		cfg.Batch = 100
	}
	if cfg.DeferRecheck <= 0 {
		cfg.DeferRecheck = defaultDeferRecheck
	}
	return &Dispatch{store: store, routes: routes, bank: bank, cfg: cfg, now: time.Now, mode: RoutingV1, pools: newPools(time.Now), quotas: newQuotaLog()}
}

type source string

const (
	fromDispatch source = "dispatch"
	fromInquiry  source = "inquiry"
	fromEvent    source = "event"
)

// report is one answer about one attempt.
type report struct {
	res        contract.BankResult
	noSameNode bool
	src        source
	eventID    string // for bank events: deduplicated, and journaled
	// answered: the middleware answered (a canonical result, not a timeout
	// or a refused connection): the attempt's first answer, if it has none
	// (O1.3).
	answered bool
	fee      *ledger.Money // the bank's fee, in the transfer's currency (O3.2)
}

// note is a log line decided inside a transaction, written after it commits.
type note func(ctx context.Context)

// RunDispatch sends the next attempt of every transfer waiting for one.
func (d *Dispatch) RunDispatch(ctx context.Context) error {
	ids, err := d.store.ListDispatchable(ctx, d.now(), d.cfg.Batch)
	if err != nil {
		return d.pgError(ctx, "transfer.dispatch", "", err)
	}
	// Each in its bank middleware's pool; one failure doesn't abandon calls
	// in flight, and a slow bank doesn't hold the run (O5.3).
	return d.runAll(ctx, len(ids), func(i int) error { return d.dispatchOne(ctx, ids[i]) })
}

func (d *Dispatch) pgError(ctx context.Context, event, id string, err error) error {
	logger.FromContext(ctx).ErrorContext(ctx, "money-out job failed", "event", event, "outcome", "failure", "reason", "pg_error",
		"transfer_id", id, "error", err)
	return err
}

// Reroute is one re-ranking at failover in active mode (orchestrator O2.4),
// appended to the transfer's reroutes: after attempt AfterAttempt failed,
// the engine v2 ran over the routes not yet tried; the candidates from
// FromIndex on are Routing's.
type Reroute struct {
	AfterAttempt int            `json:"after_attempt"`
	FromIndex    int            `json:"from_index"`
	Routing      routing.Result `json:"routing"`
}

// candidates are the routes the transfer's attempts walk through, by
// candidate_index: the routing decision's, each reroute replacing those
// from its FromIndex on.
func candidates(t repository.Transfer) []routing.Candidate {
	var r routing.Result
	_ = json.Unmarshal(t.Routing, &r)
	out := r.Candidates
	var rr []Reroute
	_ = json.Unmarshal(t.Reroutes, &rr)
	for _, x := range rr {
		from := min(x.FromIndex, len(out))
		out = append(out[:from:from], x.Routing.Candidates...)
	}
	return out
}

// dispatchOne claims a transfer, records the attempt as DISPATCHING, and
// only after that commits calls the bank middleware (P§3.5).
func (d *Dispatch) dispatchOne(ctx context.Context, id string) error {
	var (
		t       repository.Transfer
		a       repository.Attempt
		changes []change
		notes   []note
		started bool
		probe   bool
		slot    string // the bank middleware whose pool holds this call (O5.3)
	)
	err := d.store.InTx(ctx, func(tx *repository.Tx) error {
		var ok bool
		var err error
		t, ok, err = tx.TryLockTransfer(ctx, id)
		if err != nil || !ok || (t.State != transfer.Routed && t.State != transfer.AttemptFailed) {
			return err
		}
		now := d.now()
		if t.NextDispatchAt != nil && t.NextDispatchAt.After(now) {
			return nil
		}
		cands := candidates(t)
		// Its routes were used up when it came up: it was waiting for a
		// hard pin's route (O4.3).
		deferred := t.CandidateIndex >= len(cands)
		if d.mode == RoutingActive && !deferred && t.SLADeadline != nil && !now.Before(*t.SLADeadline) {
			// Its deadline passed with no attempt open (O5.2, T§9.2): it
			// fails, and the core voids the debit. A deferred transfer's
			// deadline is awaitPin's (transfer.defer).
			n, err := d.failAtDeadline(ctx, tx, &t, now, func(c change, err error) error {
				changes = append(changes, c)
				return err
			})
			notes = append(notes, n...)
			return err
		}
		// Its bank middleware's pool (O5.3), then the breaker of each
		// candidate decide, now (P§3.3): an open one is skipped for this new
		// attempt. A full pool keeps the transfer for a later run, unless
		// waiting would miss its target or deadline: then the next route with room.
		// Then the route's daily quota (O5.6, T§9.7): the claim counts the
		// attempt in route_usage_daily unless the cap is used up, and a
		// used-up route is skipped like an open breaker.
		var skipped, full, overQuota []string
		var day time.Time
		var before int64
		idx, waitAt := t.CandidateIndex, -1
		for ; idx < len(cands); idx++ {
			c := cands[idx]
			if !d.take(ctx, c.BankMiddleware) {
				if waitAt < 0 {
					waitAt = idx
				}
				if d.waitFits(t, c, now) {
					idx = waitAt
					break
				}
				full = append(full, c.BankMiddleware+"/"+c.Rail)
				continue
			}
			q, capped := d.quota(t, c)
			cday, cbefore, ok, err := tx.ClaimUsage(ctx, c.BankMiddleware, c.Rail, t.Amount, now, repository.UsageCap{Count: q.DailyCount, Amount: q.DailyAmount})
			if err != nil {
				d.pools.give(c.BankMiddleware)
				return err
			}
			if !ok {
				d.pools.give(c.BankMiddleware)
				overQuota = append(overQuota, c.BankMiddleware+"/"+c.Rail)
				if capped {
					notes = append(notes, d.quotas.note(c, q, cday, "claim"))
				}
				continue
			}
			if d.brk != nil {
				dec, ns, err := d.brk.allowTx(ctx, tx, c.BankMiddleware, c.Rail)
				notes = append(notes, ns...)
				if err != nil {
					d.pools.give(c.BankMiddleware)
					return err
				}
				if !dec.Allowed {
					d.pools.give(c.BankMiddleware)
					if err := tx.UnclaimUsage(ctx, c.BankMiddleware, c.Rail, cday, t.Amount); err != nil {
						return err
					}
					skipped = append(skipped, c.BankMiddleware+"/"+c.Rail)
					continue
				}
				probe = dec.Probe
			}
			slot, day, before = c.BankMiddleware, cday, cbefore
			break
		}
		if slot == "" && waitAt >= 0 { // only full pools, or none with room left: wait for one
			// A pool frees within a call: it comes up again at a later run,
			// behind the others (poolRecheck).
			retries := t.SameNodeRetries
			if waitAt != t.CandidateIndex {
				retries = 0
			}
			at := now.Add(poolRecheck)
			return tx.SetDispatchPlan(ctx, t.ID, waitAt, retries, &at)
		}
		if idx != t.CandidateIndex {
			if err := tx.SetDispatchPlan(ctx, t.ID, idx, 0, nil); err != nil {
				return err
			}
			t.CandidateIndex, t.SameNodeRetries = idx, 0
		}
		if t.CandidateIndex >= len(cands) { // nothing left to try
			if d.mode == RoutingActive && waits(t) { // a hard pin (O4.3), or a deferrable class's closed routes (O5.5), may wait
				ns, err := d.awaitPin(ctx, tx, &t, now, deferred, len(cands), func(c change, err error) error {
					changes = append(changes, c)
					return err
				})
				notes = append(notes, ns...)
				return err
			}
			if d.mode == RoutingActive && len(skipped)+len(overQuota) > 0 {
				// Its stored routes ran out because their breakers opened, or
				// their quotas were used up, since it was routed: the best
				// route it hasn't tried, now (O6.2).
				ns, ok, err := d.routesLeft(ctx, tx, &t, now, len(cands), append(skipped, overQuota...))
				notes = append(notes, ns...)
				if err != nil || ok {
					return err
				}
			}
			c, err := finish(ctx, tx, &t, now, contract.TransferResult{Status: contract.StatusFailed, Reason: contract.ReasonRailUnavailable,
				Attempts: t.CurrentAttempt})
			changes = append(changes, c)
			return err
		}
		cand := cands[t.CandidateIndex]
		next, deadline := now.Add(d.cfg.StaleDispatch), now.Add(d.cfg.InquiryFor)
		a = repository.Attempt{TransferID: t.ID, AttemptNo: t.CurrentAttempt + 1, RequestID: uuid.Must(uuid.NewV7()).String(),
			BankMiddleware: cand.BankMiddleware, Rail: cand.Rail, Status: "DISPATCHING", NextInquiryAt: &next, InquiryDeadline: &deadline}
		// The route's daily usage counted this attempt in this transaction
		// (T§9.7, above), and its expected cost is priced on the month's
		// count before it (T§6.1, orchestrator O3.1).
		a.UsageDate, a.ExpectedCost = &day, d.expectedCost(t, cand, before)
		if a.AttemptSeq, err = tx.InsertAttempt(ctx, a); err != nil {
			return err
		}
		if err := tx.UpdateAttempt(ctx, a); err != nil {
			return err
		}
		if err := tx.SetCurrentAttempt(ctx, t.ID, a.AttemptNo); err != nil {
			return err
		}
		if probe {
			if err := tx.SetAttemptProbe(ctx, t.ID, a.AttemptNo); err != nil {
				return err
			}
		}
		t.CurrentAttempt = a.AttemptNo
		info := map[string]any{"bank_middleware": a.BankMiddleware, "rail": a.Rail, "request_id": a.RequestID, "same_node_retry": t.SameNodeRetries}
		if len(skipped) > 0 {
			info["skipped_open_breakers"] = skipped
		}
		if len(full) > 0 {
			info["skipped_full_pools"] = full
		}
		if len(overQuota) > 0 {
			info["skipped_quota"] = overQuota
		}
		if probe {
			info["breaker_probe"] = true
		}
		detail, _ := json.Marshal(info)
		c, err := transition(ctx, tx, &t, transfer.Dispatching, contract.EventAttemptDispatching, now, contract.JournalPayload{AttemptNo: a.AttemptNo, Detail: detail})
		changes = append(changes, c)
		started = err == nil
		return err
	})
	if slot != "" && (err != nil || !started) {
		d.pools.give(slot)
	}
	if err != nil {
		return d.pgError(ctx, "transfer.dispatch", id, err)
	}
	logChanges(ctx, changes)
	for _, n := range notes {
		n(ctx)
	}
	if !started {
		return nil
	}
	defer d.pools.give(slot)
	req := contract.TransferRequest{RequestID: a.RequestID, TransferID: t.ID, AttemptNo: a.AttemptNo, AttemptSeq: a.AttemptSeq, Rail: a.Rail,
		Amount: contract.AmountOf(ledger.Money{Amount: t.Amount, Currency: t.Currency}), Beneficiary: contract.Beneficiary{BankCode: t.BankCode, AccountNo: t.AccountNo}}
	call, cancel := d.callCtx(ctx, a.BankMiddleware)
	out := d.bank.Transfer(call, a.BankMiddleware, req)
	cancel()
	logCall(ctx, "transfer.dispatch", a, out)
	if ctx.Err() != nil { // stopping: the attempt may have been sent; the inquiry job resolves it
		return nil
	}
	if d.brk != nil {
		_ = d.brk.Record(ctx, a.BankMiddleware, a.Rail, breakerKind(out), probe) // logged; the dispatch goes on
	}
	return d.applyReport(ctx, t.ID, a.AttemptNo, report{res: out.Result, noSameNode: out.NoSameNode, src: fromDispatch,
		answered: out.Reason == "ok"})
}

// quota is the route's daily cap in routing.yaml (O5.6), and whether it has
// one; none for a transfer in another currency than the config's.
func (d *Dispatch) quota(t repository.Transfer, c routing.Candidate) (routing.Quota, bool) {
	if d.routes == nil {
		return routing.Quota{}, false
	}
	ch := d.routes.Chain()
	if ch == nil || ch.Config().Currency != t.Currency {
		return routing.Quota{}, false
	}
	return ch.Config().QuotaOf(c.BankMiddleware, c.Rail)
}

// expectedCost is the route's fee for the transfer under routing.yaml's
// pricing (orchestrator O3.1), or nil: unpriced, or another currency.
func (d *Dispatch) expectedCost(t repository.Transfer, c routing.Candidate, monthCount int64) *int64 {
	if d.routes == nil {
		return nil
	}
	ch := d.routes.Chain()
	if ch == nil || ch.Config().Currency != t.Currency {
		return nil
	}
	if cost, ok := ch.Config().ExpectedCost(c.BankMiddleware, c.Rail, t.Amount, monthCount); ok {
		return &cost
	}
	return nil
}

func logCall(ctx context.Context, event string, a repository.Attempt, out bmwclient.Outcome) {
	attrs := []any{"event", event, "transfer_id", a.TransferID, "request_id", a.RequestID, "attempt_no", a.AttemptNo,
		"bank_middleware", a.BankMiddleware, "rail", a.Rail, "status", string(out.Result.Status), "result_reason", string(out.Result.Reason),
		"reached_bank", out.Result.ReachedBank, "http_status", out.HTTPStatus, "duration_ms", out.Duration.Milliseconds()}
	if a.ExpectedCost != nil {
		attrs = append(attrs, "expected_cost", *a.ExpectedCost)
	}
	log := logger.FromContext(ctx)
	if out.Reason == "ok" {
		log.InfoContext(ctx, "bank middleware answered", append(attrs, "outcome", "success")...)
		return
	}
	log.WarnContext(ctx, "bank middleware call failed", append(attrs, "outcome", "failure", "reason", out.Reason)...)
}

// RunInquiries asks about every open attempt whose inquiry is due, and
// parks those past their deadline (P§3.3). It never consults a breaker.
// First it logs the transfers newly past their sla_deadline with an attempt
// open (transfer.sla deadline_passed_open, O5.2).
func (d *Dispatch) RunInquiries(ctx context.Context) error {
	_ = d.flagOverdue(ctx) // logged there; the inquiries go on
	refs, err := d.store.ListInquiriesDue(ctx, d.now(), d.cfg.Batch)
	if err != nil {
		return d.pgError(ctx, "transfer.inquiry", "", err)
	}
	return d.runAll(ctx, len(refs), func(i int) error { return d.inquireOne(ctx, refs[i]) })
}

func (d *Dispatch) inquireOne(ctx context.Context, ref repository.AttemptRef) error {
	var (
		a       repository.Attempt
		changes []change
		ask     bool
		slot    string // the bank middleware whose pool holds this call (O5.3)
	)
	err := d.store.InTx(ctx, func(tx *repository.Tx) error {
		t, ok, err := tx.TryLockTransfer(ctx, ref.TransferID)
		if err != nil || !ok || t.CurrentAttempt != ref.AttemptNo || !t.State.AttemptOpen() {
			return err
		}
		if a, err = tx.GetAttempt(ctx, t.ID, ref.AttemptNo); err != nil {
			return err
		}
		now := d.now()
		if !a.Open() || a.NextInquiryAt == nil || a.NextInquiryAt.After(now) {
			return nil
		}
		if a.InquiryDeadline != nil && now.After(*a.InquiryDeadline) {
			a.NextInquiryAt = nil
			if err := tx.UpdateAttempt(ctx, a); err != nil {
				return err
			}
			c, err := park(ctx, tx, &t, now, "inquiry_deadline", a.AttemptNo)
			changes = append(changes, c)
			return err
		}
		if !d.take(ctx, a.BankMiddleware) {
			return nil // its bank middleware's pool is full (O5.3): still due, a later run
		}
		slot = a.BankMiddleware
		claim := now.Add(d.cfg.StaleDispatch) // a second inquirer skips it while this call is out
		a.NextInquiryAt = &claim
		ask = true
		return tx.UpdateAttempt(ctx, a)
	})
	if slot != "" && (err != nil || !ask) {
		d.pools.give(slot)
	}
	if err != nil {
		return d.pgError(ctx, "transfer.inquiry", ref.TransferID, err)
	}
	if len(changes) > 0 {
		logger.FromContext(ctx).WarnContext(ctx, "transfer parked for manual review", "event", "transfer.review", "outcome", "success",
			"reason", "inquiry_deadline", "transfer_id", ref.TransferID, "attempt_no", ref.AttemptNo, "bank_middleware", a.BankMiddleware)
		logChanges(ctx, changes)
	}
	if !ask {
		return nil
	}
	call, cancel := d.callCtx(ctx, a.BankMiddleware)
	out := d.bank.Inquire(call, a.BankMiddleware, a.Inquiry())
	cancel()
	d.pools.give(slot)
	logCall(ctx, "transfer.inquiry", a, out)
	if ctx.Err() != nil {
		return nil
	}
	res := out.Result
	if out.Reason != "ok" { // the middleware didn't answer: that says nothing about the bank
		res = bankmwUnknown
	}
	return d.applyReport(ctx, a.TransferID, a.AttemptNo, report{res: res, src: fromInquiry, answered: out.Reason == "ok"})
}

var bankmwUnknown = contract.BankResult{Status: contract.StatusUnknown, ReachedBank: true}

// park moves an open transfer to NEEDS_MANUAL_REVIEW, nothing to the core.
func park(ctx context.Context, tx *repository.Tx, t *repository.Transfer, at time.Time, why string, attemptNo int) (change, error) {
	if err := tx.SetReviewReason(ctx, t.ID, why); err != nil {
		return change{}, err
	}
	detail, _ := json.Marshal(map[string]any{"reason": why})
	c, err := transition(ctx, tx, t, transfer.NeedsManualReview, contract.EventTransferNeedsReview, at, contract.JournalPayload{AttemptNo: attemptNo, Detail: detail})
	t.ReviewReason = why
	return c, err
}

// record journals ev without a state change.
func record(ctx context.Context, tx *repository.Tx, t *repository.Transfer, eventType string, at time.Time, p contract.JournalPayload) error {
	p.TransferID, p.FromState, p.ToState, p.CoreTransactionID = t.ID, string(t.State), string(t.State), t.CoreTransactionID
	ev, err := contract.NewEvent(eventType, contract.StreamTransfer, t.ID, t.Version+1, at, t.TraceID, p)
	if err != nil {
		return err
	}
	v, err := tx.Record(ctx, t.ID, t.Version, ev)
	t.Version = v
	return err
}

func (d *Dispatch) applyReport(ctx context.Context, transferID string, attemptNo int, rep report) error {
	var (
		changes []change
		notes   []note
	)
	err := d.store.InTx(ctx, func(tx *repository.Tx) error {
		t, err := tx.LockTransfer(ctx, transferID)
		if err != nil {
			return err
		}
		a, err := tx.GetAttempt(ctx, transferID, attemptNo)
		if err != nil {
			return err
		}
		if rep.eventID != "" {
			first, err := tx.MarkProcessed(ctx, rep.eventID, contract.TopicBankEvents)
			if err != nil || !first {
				return err
			}
			detail, _ := json.Marshal(map[string]any{"request_id": a.RequestID, "bank_middleware": a.BankMiddleware, "result": rep.res,
				"current_attempt": t.CurrentAttempt})
			if err := record(ctx, tx, &t, contract.EventBankStatusReceived, d.now(), contract.JournalPayload{AttemptNo: a.AttemptNo, Detail: detail}); err != nil {
				return err
			}
		}
		// A reported fee is stored with whatever the answer does to the
		// attempt; one MOM can't use is logged and ignored (O3.2).
		var feeNote note
		rep.fee, feeNote = reportedFee(t, a, rep.res)
		changes, notes, err = d.apply(ctx, tx, &t, &a, rep)
		if feeNote != nil {
			notes = append(notes, feeNote)
		}
		return err
	})
	if err != nil {
		return d.pgError(ctx, "transfer.dispatch", transferID, err)
	}
	logChanges(ctx, changes)
	for _, n := range notes {
		n(ctx)
	}
	return nil
}

// reportedFee is the fee in res, when it is money in the transfer's
// currency (T§6.3). Any other fee is ignored, with a note that says why;
// the status applies either way.
func reportedFee(t repository.Transfer, a repository.Attempt, res contract.BankResult) (*ledger.Money, note) {
	if res.Fee == nil {
		return nil, nil
	}
	reason := ""
	m, err := contract.ParseFee(*res.Fee)
	switch {
	case res.Fee.Currency != t.Currency:
		reason = "currency_mismatch"
	case err != nil:
		reason = "invalid_fee"
	default:
		return &m, nil
	}
	feeCurrency := res.Fee.Currency
	if len(feeCurrency) > 3 {
		feeCurrency = feeCurrency[:3] // a bank's free text never reaches the logs whole
	}
	return nil, func(ctx context.Context) {
		logger.FromContext(ctx).WarnContext(ctx, "bank fee ignored", "event", "transfer.fee", "outcome", "denied", "reason", reason,
			"transfer_id", t.ID, "attempt_no", a.AttemptNo, "bank_middleware", a.BankMiddleware, "rail", a.Rail,
			"fee_currency", feeCurrency, "currency", t.Currency)
	}
}

func terminal(s contract.Status) bool {
	return s == contract.StatusSucceeded || s == contract.StatusFailed
}

// apply decides what one answer means for the transfer (P§3.2, §3.3).
func (d *Dispatch) apply(ctx context.Context, tx *repository.Tx, t *repository.Transfer, a *repository.Attempt, rep report) ([]change, []note, error) {
	now, res := d.now(), rep.res
	if res.Status == contract.StatusUnknown {
		res.ReachedBank = true
	}
	var changes []change
	add := func(c change, err error) error {
		changes = append(changes, c)
		return err
	}

	// An attempt MOM already gave up on, or one that's no longer current.
	if a.AttemptNo != t.CurrentAttempt || !a.Open() {
		if a.Status == "SUCCEEDED" || !(res.Status == contract.StatusSucceeded || res.Status == contract.StatusProcessing || res.Status == contract.StatusAccepted) {
			return nil, nil, nil // a repeat, or a failure for a failed attempt: recorded only
		}
		// Money may be moving on an attempt MOM treated as failed: a
		// possible double payment (Review Focus 1). Never finish it.
		parked := false
		switch {
		case t.State == transfer.NeedsManualReview:
			if err := tx.SetReviewReason(ctx, t.ID, "late_event"); err != nil {
				return nil, nil, err
			}
		case !t.State.Terminal():
			if err := add(park(ctx, tx, t, now, "late_event", a.AttemptNo)); err != nil {
				return nil, nil, err
			}
			parked = true
		}
		state := t.State
		return changes, []note{func(ctx context.Context) {
			logger.FromContext(ctx).ErrorContext(ctx, "bank reports money moving on an attempt MOM had given up on", "event", "transfer.late_event",
				"outcome", "failure", "reason", "possible_double_payment", "transfer_id", t.ID, "attempt_no", a.AttemptNo,
				"current_attempt", t.CurrentAttempt, "bank_middleware", a.BankMiddleware, "status", string(res.Status), "state", string(state), "parked", parked)
			// The route is quarantined as degraded (O5.1): routing skips it
			// while a better one remains. A failed write is logged there.
			_ = health.Quarantine(ctx, d.store, a.BankMiddleware, a.Rail, now)
		}}, nil
	}
	if t.State == transfer.NeedsManualReview && (t.ReviewReason == "late_event" || t.ReviewReason == "recon" || !terminal(res.Status)) {
		// A possible double payment, or a reconciliation mismatch, waits for
		// ops; a transfer parked at the inquiry deadline moves only on a
		// final answer (Q4).
		return nil, nil, nil
	}
	if rep.src == fromDispatch && a.Status != "DISPATCHING" && !terminal(res.Status) {
		return nil, nil, nil // a bank event got here first; the synchronous answer is older
	}
	a.Reason, a.RetryElsewhere, a.ReachedBank, a.BankRawCode = string(res.Reason), res.RetryElsewhere, res.ReachedBank, res.BankRawCode
	if rep.fee != nil {
		a.ActualFee, a.FeeCurrency = &rep.fee.Amount, rep.fee.Currency
	}
	if res.Status == contract.StatusFailed && !res.ReachedBank && a.UsageDate != nil {
		// Provably never sent: the route's usage is given back (planning
		// change 6), so it uses up no volume tier or quota.
		if _, err := tx.ReleaseUsage(ctx, a.TransferID, a.AttemptNo, t.Amount); err != nil {
			return nil, nil, err
		}
		a.UsageDate = nil
	}
	if rep.answered && a.FirstAnswerAt == nil {
		a.FirstAnswerAt = &now
	}
	if res.Status == contract.StatusUnknown && a.UnknownAt == nil {
		a.UnknownAt = &now
	}
	if terminal(res.Status) {
		a.FinalAt = &now
	}
	if res.BankReference != "" {
		a.BankReference = res.BankReference
	}
	dm := map[string]any{"request_id": a.RequestID, "bank_middleware": a.BankMiddleware, "rail": a.Rail, "source": rep.src,
		"status": res.Status, "reason": res.Reason, "retry_elsewhere": res.RetryElsewhere, "reached_bank": res.ReachedBank,
		"bank_reference": res.BankReference, "bank_raw_code": res.BankRawCode}
	if rep.fee != nil {
		dm["fee"] = rep.fee.Amount // the stored actual_fee, in the transfer's currency (O3.2)
	}
	detail, _ := json.Marshal(dm)
	jp := contract.JournalPayload{AttemptNo: a.AttemptNo, Detail: detail}
	schedule := func() {
		if rep.src != fromEvent || a.NextInquiryAt == nil {
			// The class's inquiry schedule from the first answer (O5.4,
			// T§9.3), else every MOM_INQUIRY_INTERVAL.
			from := now
			if a.FirstAnswerAt != nil {
				from = *a.FirstAnswerAt
			}
			next := d.routes.Chain().Config().NextInquiry(t.ServiceClass, from, now, d.cfg.InquiryInterval)
			a.NextInquiryAt = &next
		}
	}
	result := contract.TransferResult{BankMiddleware: a.BankMiddleware, Rail: a.Rail, BankReference: a.BankReference, Attempts: t.CurrentAttempt}

	switch res.Status {
	case contract.StatusSucceeded:
		a.Status, a.NextInquiryAt = "SUCCEEDED", nil
		if err := tx.UpdateAttempt(ctx, *a); err != nil {
			return nil, nil, err
		}
		result.Status = contract.StatusSucceeded
		return changes, nil, add(finish(ctx, tx, t, now, result))

	case contract.StatusFailed:
		a.Status, a.NextInquiryAt = "FAILED", nil
		if err := tx.UpdateAttempt(ctx, *a); err != nil {
			return nil, nil, err
		}
		result.Status, result.Reason = contract.StatusFailed, res.Reason
		if t.State == transfer.NeedsManualReview { // the parked attempt's answer: done, no failover (Q4)
			return changes, nil, add(finish(ctx, tx, t, now, result))
		}
		if err := add(transition(ctx, tx, t, transfer.AttemptFailed, contract.EventAttemptFailed, now, jp)); err != nil {
			return nil, nil, err
		}
		retries := d.routes.Chain().Config().SameNodeRetries(a.BankMiddleware)
		var ns []note
		if !res.ReachedBank && !rep.noSameNode && t.SameNodeRetries < retries { // provably not sent: again, here, later
			at := now.Add(d.backoff(t.SameNodeRetries))
			route := routing.Candidate{BankMiddleware: a.BankMiddleware, Rail: a.Rail}
			if d.fits(*t, route, at) {
				return changes, nil, tx.SetDispatchPlan(ctx, t.ID, t.CandidateIndex, t.SameNodeRetries+1, &at)
			}
			// The time budget (O5.2): a retry here can't finish by the
			// deadline; a failover may still.
			ns = append(ns, d.noTime(*t, a.AttemptNo, route, "same_node_retry", res.Reason))
		}
		switch {
		case res.RetryElsewhere && d.mode == RoutingActive: // failover, to the best route not yet tried, now (O2.4)
			more, err := d.reroute(ctx, tx, t, a, now, result, add)
			return changes, append(ns, more...), err
		case res.RetryElsewhere && t.CandidateIndex+1 < len(candidates(*t)): // definitive, and allowed elsewhere: failover
			return changes, ns, tx.SetDispatchPlan(ctx, t.ID, t.CandidateIndex+1, 0, nil)
		}
		return changes, ns, add(finish(ctx, tx, t, now, result))

	case contract.StatusAccepted:
		if a.Status != "DISPATCHING" {
			return nil, nil, nil // never back from PROCESSING or UNKNOWN
		}
		a.Status = "ACCEPTED"
		schedule()
		if err := tx.UpdateAttempt(ctx, *a); err != nil {
			return nil, nil, err
		}
		return changes, nil, add(transition(ctx, tx, t, transfer.Accepted, contract.EventAttemptAccepted, now, jp))

	case contract.StatusProcessing, contract.StatusUnknown:
		to, status, ev := transfer.Processing, "PROCESSING", contract.EventAttemptProcessing
		if res.Status == contract.StatusUnknown {
			to, status, ev = transfer.Unknown, "UNKNOWN", contract.EventAttemptUnknown
		}
		a.Status = status
		schedule()
		if err := tx.UpdateAttempt(ctx, *a); err != nil {
			return nil, nil, err
		}
		if t.State == to {
			return changes, nil, nil
		}
		return changes, nil, add(transition(ctx, tx, t, to, ev, now, jp))
	}
	return nil, nil, fmt.Errorf("apply: status %q", res.Status)
}

// reroute runs the engine v2 again at a failover in active mode
// (orchestrator O2.4, T§8.4): over the routes the transfer hasn't tried,
// with the health snapshot of now. The ranking is appended to the transfer
// and journaled as TransferRerouted, without a state change; the next
// attempt takes its first route. With nothing left, the transfer fails with
// the attempt's result, as when the stored list runs out. It's only called
// for a definite failure of the current attempt, under the transfer's lock:
// never while an attempt is open (Review Focus 1).
func (d *Dispatch) reroute(ctx context.Context, tx *repository.Tx, t *repository.Transfer, a *repository.Attempt, now time.Time,
	result contract.TransferResult, add func(change, error) error) ([]note, error) {
	tried, err := tx.Attempts(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	var exclude []routing.Candidate
	for _, x := range tried {
		if c := (routing.Candidate{BankMiddleware: x.BankMiddleware, Rail: x.Rail}); !slices.Contains(exclude, c) {
			exclude = append(exclude, c)
		}
	}
	res := d.routes.ChainFor(routing.ModeV2).Route(ctx, routing.Request{TransferID: t.ID, Amount: t.Amount, Currency: t.Currency,
		BankCode: t.BankCode, Now: now, ServiceClass: t.ServiceClass, Exclude: exclude, ClientID: t.ClientID, Hint: t.RoutingHint,
		Deadline: deadlineOf(*t)})
	if len(res.Candidates) > 0 && !d.fits(*t, res.Candidates[0], now) { // the time budget: no failover that can't finish (O5.2)
		if err := add(finish(ctx, tx, t, now, result)); err != nil {
			return nil, err
		}
		return []note{d.noTime(*t, a.AttemptNo, res.Candidates[0], "failover", result.Reason)}, nil
	}
	from := t.CandidateIndex + 1
	entry, err := json.Marshal(Reroute{AfterAttempt: a.AttemptNo, FromIndex: from, Routing: res})
	if err != nil {
		return nil, err
	}
	if err := tx.AppendReroute(ctx, t.ID, entry, from); err != nil {
		return nil, err
	}
	detail, err := json.Marshal(map[string]any{"after_attempt": a.AttemptNo, "from_index": from, "config_version": res.ConfigVersion,
		"candidates": res.Candidates})
	if err != nil {
		return nil, err
	}
	if err := record(ctx, tx, t, contract.EventTransferRerouted, now, contract.JournalPayload{AttemptNo: a.AttemptNo, Detail: detail}); err != nil {
		return nil, err
	}
	attrs := []any{"event", "transfer.reroute", "cause", "failover", "transfer_id", t.ID, "attempt_no", a.AttemptNo, "from_bank_middleware", a.BankMiddleware,
		"from_rail", a.Rail, "result_reason", a.Reason, "service_class", t.ServiceClass, "client_id", t.ClientID,
		"config_version", res.ConfigVersion}
	if ids := policiesOf(res); len(ids) > 0 {
		attrs = append(attrs, "policies", ids)
	}
	if len(res.Candidates) == 0 {
		if err := add(finish(ctx, tx, t, now, result)); err != nil {
			return nil, err
		}
		return []note{func(ctx context.Context) {
			logger.FromContext(ctx).WarnContext(ctx, "no route left at failover; failed", append(attrs, "outcome", "denied", "reason", "no_candidate",
				"amount", t.Amount, "currency", t.Currency)...)
		}}, nil
	}
	firstRoute := res.Candidates[0]
	return []note{func(ctx context.Context) {
		logger.FromContext(ctx).InfoContext(ctx, "transfer rerouted at failover", append(append(attrs, "outcome", "success",
			"candidates", len(res.Candidates), "bank_middleware", firstRoute.BankMiddleware, "rail", firstRoute.Rail), scoreAttrs("", res)...)...)
	}}, nil
}

// backoff is base × 2^n, at most RetryMax, ±20 % jitter.
func (d *Dispatch) backoff(n int) time.Duration {
	b := d.cfg.RetryBase << n
	if b <= 0 || b > d.cfg.RetryMax {
		b = d.cfg.RetryMax
	}
	return time.Duration(float64(b) * (0.8 + 0.4*rand.Float64()))
}

var requestIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ReceiveBankEvent applies one BankStatusReported from
// money-out.bank-events.v1. Its error is only for failures worth retrying
// (the database); an event that can't apply is logged and skipped.
func (d *Dispatch) ReceiveBankEvent(ctx context.Context, e contract.Envelope) error {
	log := logger.FromContext(ctx)
	deny := func(reason string, attrs ...any) error {
		log.WarnContext(ctx, "bank event refused", append([]any{"event", "transfer.bank_event", "outcome", "denied", "reason", reason,
			"event_id", e.EventID}, attrs...)...)
		return nil
	}
	var p contract.BankStatusReported
	if e.EventType != contract.EventBankStatusReported || e.DecodePayload(&p) != nil || p.Result.Validate() != nil ||
		!requestIDPattern.MatchString(p.RequestID) || !requestIDPattern.MatchString(e.EventID) {
		return deny("invalid_input")
	}
	a, err := d.store.AttemptByRequestID(ctx, p.RequestID)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return deny("unknown_attempt", "transfer_id", p.TransferID, "request_id", p.RequestID)
	case err != nil:
		return err
	case a.TransferID != p.TransferID:
		return deny("unknown_attempt", "transfer_id", p.TransferID, "request_id", p.RequestID)
	}
	if err := d.applyReport(ctx, a.TransferID, a.AttemptNo, report{res: p.Result, src: fromEvent, eventID: e.EventID, answered: true}); err != nil {
		return err
	}
	log.InfoContext(ctx, "bank event received", "event", "transfer.bank_event", "outcome", "success", "event_id", e.EventID,
		"transfer_id", a.TransferID, "request_id", a.RequestID, "attempt_no", a.AttemptNo, "bank_middleware", a.BankMiddleware,
		"status", string(p.Result.Status))
	return nil
}
