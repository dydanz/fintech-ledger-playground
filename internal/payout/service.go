package payout

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"fintech-ledger-playground/internal/logger"
)

// Config tunes the debit retries.
type Config struct {
	RetryBase      time.Duration // the first retry's delay; doubles per attempt
	RetryMax       time.Duration // the longest delay
	FirstRetry     time.Duration // when the resume job first retries a new payout: after the request path's own attempt
	BatchSize      int           // payouts per resume run
	InFlightMaxAge time.Duration // money in flight longer than this is an error (S4)
	HintClients    []string      // PAYOUT_ROUTE_HINT_CLIENTS: the clients that may send a routing_hint (O4.4, T§7.3)
}

// Service records payouts, debits them through ledger-api, and emits one
// command per debited payout.
type Service struct {
	store  *Store
	ledger Ledger
	cfg    Config
	now    func() time.Time
}

func NewService(store *Store, l Ledger, cfg Config) *Service {
	if cfg.BatchSize < 1 {
		cfg.BatchSize = 100
	}
	return &Service{store: store, ledger: l, cfg: cfg, now: time.Now}
}

// Request records r (or finds it, for a retry) and makes one debit attempt.
// The payout it returns is REQUESTED (debited, the command in the outbox),
// REFUSED (the core said no, nothing moved, no command), or DEBITING (not
// decided yet: the resume job keeps trying with the same key). A retry of a
// decided payout replays it; one with the same transfer_id and another body
// is ErrConflict. The bool reports a retry.
func (s *Service) Request(ctx context.Context, r Request) (Payout, bool, error) {
	log := logger.FromContext(ctx)
	base := []any{"event", "payout.request", "client_id", r.ClientID}
	if uuidPattern.MatchString(r.TransferID) { // never log a caller's malformed identifier
		base = append(base, "transfer_id", r.TransferID)
	}
	if r.HintGiven && !slices.Contains(s.cfg.HintClients, r.ClientID) { // a hint is granted, never assumed (Q8)
		log.WarnContext(ctx, "payout refused", append(base, "outcome", "denied", "reason", "invalid_input", "routing_hint_granted", false)...)
		return Payout{}, false, fmt.Errorf("%w: routing_hint is not granted to this client", ErrInvalid)
	}
	if err := r.Validate(); err != nil {
		log.WarnContext(ctx, "payout refused", append(base, "outcome", "denied", "reason", "invalid_input")...)
		return Payout{}, false, err
	}
	base = append(base, "account_id", r.AccountID, "amount", r.Amount, "currency", r.Currency)
	p, created, err := s.store.Create(ctx, r, s.cfg.FirstRetry)
	if err != nil {
		log.ErrorContext(ctx, "payout not recorded", append(base, "outcome", "failure", "reason", "pg_error", "error", err)...)
		return Payout{}, false, err
	}
	if !created && p.RequestHash != r.Hash() {
		log.WarnContext(ctx, "payout refused", append(base, "outcome", "denied", "reason", "conflict")...)
		return Payout{}, false, ErrConflict
	}
	if p.Stage != StageDebiting { // decided: replay it
		s.logDecided(ctx, p, true)
		return p, true, nil
	}
	p, err = s.debit(ctx, p, !created)
	return p, !created, err
}

// Resume retries every due DEBITING payout once (worker job
// payout_debit_resume). A debit that settled while its caller's request
// failed is found here, so no debited payout is left without its command.
func (s *Service) Resume(ctx context.Context) error {
	due, err := s.store.ListDue(ctx, s.cfg.BatchSize)
	if err != nil {
		logger.FromContext(ctx).ErrorContext(ctx, "payout resume failed", "event", "payout.request", "outcome", "failure",
			"reason", "pg_error", "error", err)
		return err
	}
	for _, p := range due {
		if ctx.Err() != nil {
			return nil
		}
		if _, err := s.debit(ctx, p, true); err != nil && ctx.Err() == nil {
			return err
		}
	}
	return nil
}

// debit makes one debit attempt for a DEBITING payout and records its verdict.
func (s *Service) debit(ctx context.Context, p Payout, retry bool) (Payout, error) {
	log := logger.FromContext(ctx)
	start := s.now()
	a, callErr := s.ledger.Debit(ctx, DebitCall{AccountID: p.AccountID, Amount: p.Amount, Currency: p.Currency,
		TransferID: p.TransferID, TraceID: p.TraceID})
	dur := float64(s.now().Sub(start).Microseconds()) / 1000
	v, why := Classify(a, callErr)
	attrs := []any{"event", "payout.request", "transfer_id", p.TransferID, "account_id", p.AccountID, "amount", p.Amount,
		"currency", p.Currency, "client_id", p.ClientID, "duplicate", retry, "attempt", p.DebitAttempts + 1,
		"http_status", a.HTTPStatus, "duration_ms", dur}
	pgFail := func(err error) (Payout, error) {
		log.ErrorContext(ctx, "payout not updated", append(attrs, "outcome", "failure", "reason", "pg_error", "error", err)...)
		return p, err
	}
	switch v {
	case Settled:
		p.DebitTransactionID = a.TransactionID
		cmd, err := Command(p, s.now())
		if err != nil {
			return pgFail(err)
		}
		moved, err := s.store.MarkRequested(ctx, p.TransferID, a.TransactionID, cmd)
		if err != nil {
			return pgFail(err)
		}
		if !moved { // another attempt recorded it first
			return s.reload(ctx, p, retry)
		}
		p.Stage = StageRequested
		log.InfoContext(ctx, "payout debited and requested", append(attrs, "outcome", "success", "stage", string(p.Stage),
			"core_transaction_id", p.DebitTransactionID, "command_event_id", cmd.EventID)...)
		return p, nil
	case Refused:
		code := a.Code
		moved, err := s.store.MarkRefused(ctx, p.TransferID, a.HTTPStatus, code)
		if err != nil {
			return pgFail(err)
		}
		if !moved {
			return s.reload(ctx, p, retry)
		}
		p.Stage, p.RefusalStatus, p.RefusalCode = StageRefused, a.HTTPStatus, code
		log.WarnContext(ctx, "payout refused by the core", append(attrs, "outcome", "denied", "reason", why, "stage", string(p.Stage))...)
		return p, nil
	}
	// Retry or Rejected: nothing decided. Try again later with the same key.
	delay := s.backoff(p.DebitAttempts)
	if err := s.store.Reschedule(ctx, p.TransferID, delay); err != nil {
		return pgFail(err)
	}
	p.DebitAttempts++
	attrs = append(attrs, "outcome", "failure", "reason", why, "dependency", "ledger-api", "stage", string(p.Stage),
		"retry_in", delay.String())
	if callErr != nil {
		attrs = append(attrs, "error", callErr)
	}
	if v == Rejected {
		log.ErrorContext(ctx, "payout debit rejected by ledger-api, retrying", attrs...)
	} else {
		log.WarnContext(ctx, "payout debit not settled, retrying", attrs...)
	}
	return p, nil
}

// reload returns the payout as another attempt left it, logging that outcome.
func (s *Service) reload(ctx context.Context, p Payout, retry bool) (Payout, error) {
	q, err := s.store.Get(ctx, p.TransferID)
	if err != nil {
		logger.FromContext(ctx).ErrorContext(ctx, "payout not read", "event", "payout.request", "outcome", "failure",
			"reason", "pg_error", "error", err, "transfer_id", p.TransferID)
		return p, err
	}
	s.logDecided(ctx, q, retry)
	return q, nil
}

func (s *Service) logDecided(ctx context.Context, p Payout, retry bool) {
	log := logger.FromContext(ctx)
	attrs := []any{"event", "payout.request", "transfer_id", p.TransferID, "account_id", p.AccountID, "amount", p.Amount,
		"currency", p.Currency, "client_id", p.ClientID, "duplicate", retry, "stage", string(p.Stage)}
	if p.Stage == StageRefused {
		_, why := Classify(Answer{HTTPStatus: p.RefusalStatus, Code: p.RefusalCode}, nil)
		log.WarnContext(ctx, "payout refused by the core", append(attrs, "outcome", "denied", "reason", why)...)
		return
	}
	log.InfoContext(ctx, "payout already requested", append(attrs, "outcome", "success", "core_transaction_id", p.DebitTransactionID)...)
}

// CheckInFlight reports the money in flight, per currency (worker job
// payout_in_flight, T§12.3 S4): payouts in DEBITING (the debit may have
// settled unseen), REQUESTED (debited, MOM's result not in) or RELEASING
// (failed, the void not settled). payout_clearing's balance can't show this,
// because it also holds the paid-out money. A currency with money in flight
// longer than InFlightMaxAge is an error (alert money-out-in-flight); one
// with younger money only, or no payouts in flight at all, is one info line.
func (s *Service) CheckInFlight(ctx context.Context) error {
	log := logger.FromContext(ctx)
	rows, err := s.store.InFlight(ctx, s.cfg.InFlightMaxAge)
	if err != nil {
		log.WarnContext(ctx, "money in flight not checked", "event", "payout.in_flight", "outcome", "failure",
			"reason", "pg_error", "dependency", "postgres", "error", err)
		return err
	}
	if len(rows) == 0 {
		log.InfoContext(ctx, "no money in flight", "event", "payout.in_flight", "outcome", "success", "open", 0)
		return nil
	}
	now := s.now()
	for _, r := range rows {
		attrs := []any{"event", "payout.in_flight", "currency", r.Currency, "open", r.Open, "open_amount", r.OpenAmount,
			"oldest_age_s", int64(now.Sub(r.Oldest).Seconds()), "max_age", s.cfg.InFlightMaxAge.String()}
		if r.Old == 0 {
			log.InfoContext(ctx, "money in flight", append(attrs, "outcome", "success")...)
			continue
		}
		log.ErrorContext(ctx, "money in flight too long", append(attrs, "outcome", "failure", "reason", "too_old",
			"count", r.Old, "amount", r.OldAmount, "transfer_id", r.OldestTransferID)...)
	}
	return nil
}

// Get returns a payout.
func (s *Service) Get(ctx context.Context, transferID string) (Payout, error) {
	return s.store.Get(ctx, transferID)
}

func (s *Service) backoff(attempts int) time.Duration {
	d := s.cfg.RetryBase
	for i := 0; i < attempts && d < s.cfg.RetryMax; i++ {
		d *= 2
	}
	return min(d, s.cfg.RetryMax)
}

// IsRefusal reports whether err is the caller's fault (a 4xx).
func IsRefusal(err error) bool { return errors.Is(err, ErrInvalid) || errors.Is(err, ErrConflict) }
