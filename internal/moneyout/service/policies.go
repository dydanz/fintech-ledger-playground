package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/policy"
	"fintech-ledger-playground/internal/moneyout/repository"
)

// Errors of `policy add|retire` the operator must correct (exit 2); any
// other error is a failure (exit 1).
var (
	ErrInvalidPolicy  = errors.New("policy refused")   // invalid_input, reason_required, not_found
	ErrPolicyConflict = errors.New("policy conflicts") // conflict: another live pin of the client
)

// Policies adds and retires client routing policies (orchestrator T§7.2,
// O4.1): each change in one transaction with its PolicyChanged journal
// event (stream policy, key policy_id) and a NOTIFY policy_changed that
// makes every instance's cache reload, then one transfer.policy_change
// line. Who and why are stored and journaled; the reason text is never
// logged.
type Policies struct {
	store *repository.Store
}

// NewPolicies returns the policy service over store.
func NewPolicies(store *repository.Store) *Policies { return &Policies{store: store} }

// Add validates p against env (policy.Validate), refuses it when it
// conflicts with a live pin of the same client (checked under the client's
// lock, so two adds can't both pass), and stores it.
func (s *Policies) Add(ctx context.Context, p policy.Policy, env policy.Env) (policy.Policy, error) {
	attrs := []any{"event", "transfer.policy_change", "action", "add", "client_id", p.ClientID, "kind", string(p.Kind), "actor", p.CreatedBy}
	log := logger.FromContext(ctx)
	p, err := policy.Validate(p, env)
	var pe *policy.Error
	if errors.As(err, &pe) {
		log.WarnContext(ctx, "policy refused", append(attrs, "outcome", "denied", "reason", pe.Reason)...)
		return policy.Policy{}, fmt.Errorf("%w: %s", ErrInvalidPolicy, pe.Msg)
	}
	p.ID, p.Version = uuid.NewString(), 1
	attrs = append(attrs, "policy_id", p.ID)
	if p.Kind == policy.Pin {
		attrs = append(attrs, "mode", string(p.Mode))
	}
	var conflict policy.Policy
	err = s.store.InTx(ctx, func(tx *repository.Tx) error {
		live, err := tx.LockClientPolicies(ctx, p.ClientID, env.Now)
		if err != nil {
			return err
		}
		for _, other := range live {
			if policy.Conflicts(p, other) {
				conflict = other
				return ErrPolicyConflict
			}
		}
		ev, err := contract.NewEvent(contract.EventPolicyChanged, contract.StreamPolicy, p.ID, 1, env.Now, "",
			map[string]any{"action": "add", "policy": p}) // the durable record, with the reason
		if err != nil {
			return err
		}
		return tx.InsertPolicy(ctx, p, ev)
	})
	switch {
	case errors.Is(err, ErrPolicyConflict):
		log.WarnContext(ctx, "policy refused", append(attrs, "outcome", "denied", "reason", "conflict", "conflicts_with", conflict.ID)...)
		return policy.Policy{}, fmt.Errorf("%w with live pin %s (retire it first, or narrow --service-class, --beneficiary-bank, the amounts or the dates)",
			ErrPolicyConflict, conflict.ID)
	case err != nil:
		log.ErrorContext(ctx, "policy not added", append(attrs, "outcome", "failure", "reason", "pg_error", "error", err)...)
		return policy.Policy{}, err
	}
	log.InfoContext(ctx, "policy added", append(attrs, "outcome", "success", "valid_from", p.ValidFrom, "valid_until", p.ValidUntil)...)
	return p, nil
}

// Retire ends a policy now, recording who and why. changed is false, and
// nothing is written, when it was already retired.
func (s *Policies) Retire(ctx context.Context, id, by, reason string, now time.Time) (p policy.Policy, changed bool, err error) {
	reason = strings.TrimSpace(reason)
	attrs := []any{"event", "transfer.policy_change", "action", "retire", "policy_id", id, "actor", by}
	log := logger.FromContext(ctx)
	denied := func(why, msg string) (policy.Policy, bool, error) {
		log.WarnContext(ctx, "policy retire refused", append(attrs, "outcome", "denied", "reason", why)...)
		return policy.Policy{}, false, fmt.Errorf("%w: %s", ErrInvalidPolicy, msg)
	}
	n := utf8.RuneCountInString(reason)
	switch {
	case by == "" || utf8.RuneCountInString(by) > 100:
		return denied("invalid_input", "--by must be 1-100 characters")
	case uuid.Validate(id) != nil:
		return denied("invalid_input", "the policy id must be a UUID")
	case n < 10 || n > 500:
		return denied("reason_required", "--reason must be 10-500 characters")
	}
	err = s.store.InTx(ctx, func(tx *repository.Tx) error {
		if p, err = tx.LockPolicy(ctx, id); err != nil || p.Retired() {
			return err
		}
		p.RetiredAt, p.RetiredBy, p.RetireReason = now, by, reason
		ev, err := contract.NewEvent(contract.EventPolicyChanged, contract.StreamPolicy, p.ID, p.Version+1, now, "",
			map[string]any{"action": "retire", "policy_id": p.ID, "client_id": p.ClientID, "retired_by": by, "retire_reason": reason})
		if err != nil {
			return err
		}
		if err := tx.RetirePolicy(ctx, p, ev); err != nil {
			return err
		}
		p.Version, changed = p.Version+1, true
		return nil
	})
	switch {
	case errors.Is(err, repository.ErrPolicyNotFound):
		return denied("not_found", "no policy "+id)
	case err != nil:
		log.ErrorContext(ctx, "policy not retired", append(attrs, "outcome", "failure", "reason", "pg_error", "error", err)...)
		return policy.Policy{}, false, err
	}
	attrs = append(attrs, "client_id", p.ClientID, "kind", string(p.Kind))
	log.InfoContext(ctx, "policy retired", append(attrs, "outcome", "success", "changed", changed)...)
	return p, changed, nil
}

// List is `policy list`: the client's ("" = all) live policies, or every
// row with all.
func (s *Policies) List(ctx context.Context, clientID string, all bool, now time.Time) ([]policy.Policy, error) {
	return s.store.ListPolicies(ctx, clientID, all, now)
}
