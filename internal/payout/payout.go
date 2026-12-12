// Package payout is payout-adapter (spec/money-out TRD §2.1): the core's
// outbound port. It turns "pay this beneficiary from this account" into a
// debit into the SYSTEM ledger payout_clearing (H1, T§2.2), made through
// ledger-api like any other client, and then into one do_transfer command for
// money-out-middleware, written to its own outbox in the same transaction
// that records the debit. It changes no core code, schema or route.
package payout

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"fintech-ledger-playground/internal/ledger"
	"fintech-ledger-playground/internal/moneyout/contract"
)

// Stage is where a payout is (payout.payouts.stage).
type Stage string

const (
	StageDebiting  Stage = "DEBITING"  // recorded; the debit isn't settled yet and is retried with the same key
	StageRefused   Stage = "REFUSED"   // the core refused the debit: no money moved, no command
	StageRequested Stage = "REQUESTED" // debited; do_transfer is in the outbox
	StageSucceeded Stage = "SUCCEEDED" // MOM paid it: the debit is final, no core entry (H1); acked
	StageReleasing Stage = "RELEASING" // MOM failed it: the void isn't settled yet and is retried with the same key
	StageReleased  Stage = "RELEASED"  // the void settled: the money is back; acked
)

// ClearingLedger is the SYSTEM ledger every payout is debited into.
const ClearingLedger = "payout_clearing"

// MaxMetadata is the caller's metadata limit, as the core's (L§1.3).
const MaxMetadata = 4096

var (
	ErrInvalid  = errors.New("payout: invalid request")
	ErrConflict = errors.New("payout: transfer_id already used with another request")
	ErrNotFound = errors.New("payout: not found")
)

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Request is a caller's POST /internal/v1/payouts.
type Request struct {
	ClientID    string
	TransferID  string // the caller's: the idempotency key end to end
	AccountID   string
	Amount      int64 // minor units
	Currency    string
	Beneficiary contract.Beneficiary
	Metadata    json.RawMessage // optional JSON object, passed to MOM in the command
	// ServiceClass is the class of service the caller asked for, "" for
	// none (orchestrator O1.2): MOM derives it from the amount.
	ServiceClass string
	// RoutingHint is the bank middleware the caller prefers for this payout
	// (orchestrator O4.4, T§7.3), "" for none; HintGiven says the request
	// had a routing_hint at all (so an empty one is refused, not ignored).
	// Only clients granted it (PAYOUT_ROUTE_HINT_CLIENTS) may send one.
	RoutingHint string
	HintGiven   bool
	TraceID     string
}

// Validate refuses anything MOM would refuse, before money moves: a debit
// whose command can't be delivered would hold the money for nothing.
func (r Request) Validate() error {
	switch {
	case !uuidPattern.MatchString(r.TransferID):
		return fmt.Errorf("%w: transfer_id must be a lowercase UUID", ErrInvalid)
	case !uuidPattern.MatchString(r.AccountID):
		return fmt.Errorf("%w: account_id must be a lowercase UUID", ErrInvalid)
	case ledger.ValidateAmount(r.Amount, contract.DefaultMoneyRules.MaxAmount) != nil:
		return fmt.Errorf("%w: amount must be an integer from 1 to %d", ErrInvalid, contract.DefaultMoneyRules.MaxAmount)
	case len(r.Metadata) > MaxMetadata:
		return fmt.Errorf("%w: metadata must be at most %d bytes", ErrInvalid, MaxMetadata)
	}
	if r.ServiceClass != "" && !slices.Contains(contract.ServiceClasses, r.ServiceClass) {
		return fmt.Errorf("%w: service_class must be one of %s", ErrInvalid, strings.Join(contract.ServiceClasses, ", "))
	}
	if r.HintGiven && r.RoutingHint == "" {
		return fmt.Errorf("%w: routing_hint.prefer_bank_middleware must name a bank middleware", ErrInvalid)
	}
	if _, ok := contract.DefaultMoneyRules.Exponents[r.Currency]; !ok {
		return fmt.Errorf("%w: currency %q is not supported", ErrInvalid, r.Currency)
	}
	if len(r.Metadata) > 0 {
		m, err := decodeObject(r.Metadata)
		if err != nil {
			return fmt.Errorf("%w: metadata must be a JSON object", ErrInvalid)
		}
		if _, ok := m["core_transaction_id"]; ok {
			return fmt.Errorf("%w: metadata.core_transaction_id is set by the adapter", ErrInvalid)
		}
	}
	// The command MOM will get, with a stand-in for the debit's id.
	cmd, err := command(Payout{TransferID: r.TransferID, ClientID: r.ClientID, Amount: r.Amount, Currency: r.Currency,
		Beneficiary: r.Beneficiary, Metadata: r.Metadata, DebitTransactionID: r.TransferID, CreatedAt: time.Now(),
		ServiceClass: r.ServiceClass, RoutingHint: r.RoutingHint})
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := cmd.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return nil
}

// Hash is the SHA-256 of the request's canonical form: a retry with the same
// transfer_id must match it, or it's refused with ErrConflict. Metadata is
// compared by value (key order and spacing don't count; numbers keep every
// digit). service_class and routing_hint count only when given, so a payout
// from before them hashes as it did (O1.2, O4.4).
func (r Request) Hash() string {
	var meta any
	if len(r.Metadata) > 0 {
		m, err := decodeObject(r.Metadata)
		if err == nil {
			meta = m
		} else {
			meta = string(r.Metadata)
		}
	}
	b, _ := json.Marshal(struct {
		ClientID    string               `json:"client_id"`
		AccountID   string               `json:"account_id"`
		Amount      int64                `json:"amount"`
		Currency    string               `json:"currency"`
		Beneficiary contract.Beneficiary `json:"beneficiary"`
		Metadata    any                  `json:"metadata"`
		Class       string               `json:"service_class,omitempty"`
		Hint        string               `json:"routing_hint,omitempty"`
	}{r.ClientID, r.AccountID, r.Amount, r.Currency, r.Beneficiary, meta, r.ServiceClass, r.RoutingHint})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func decodeObject(raw json.RawMessage) (map[string]any, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var m map[string]any
	if err := d.Decode(&m); err != nil {
		return nil, err
	}
	if m == nil || d.More() {
		return nil, errors.New("not a single JSON object")
	}
	return m, nil
}

// Payout is a payout.payouts row.
type Payout struct {
	TransferID         string
	RequestHash        string
	ClientID           string
	AccountID          string
	Amount             int64
	Currency           string
	Beneficiary        contract.Beneficiary
	Metadata           json.RawMessage
	ServiceClass       string // asked for by the caller; "" for none (O1.2)
	RoutingHint        string // the granted caller's soft bank middleware preference; "" for none (O4.4)
	Stage              Stage
	DebitTransactionID string
	RefusalStatus      int
	RefusalCode        string
	DebitAttempts      int
	NextAttemptAt      time.Time
	ResultEventID      string // the money-out.results.v1 event applied
	ResultStatus       string // SUCCEEDED or FAILED
	VoidTransactionID  string // the core's void, once RELEASED
	ReleaseAttempts    int
	NextReleaseAt      *time.Time
	TraceID            string
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

// Command is the do_transfer envelope for a debited payout (T§3.2): stream
// version 1 of the transfer, requested when the payout was recorded, with the
// caller's metadata plus core_transaction_id, the debit MOM references.
func Command(p Payout, at time.Time) (contract.Envelope, error) {
	cmd, err := command(p)
	if err != nil {
		return contract.Envelope{}, err
	}
	return contract.NewEvent(contract.EventTransferRequested, contract.StreamTransfer, p.TransferID, 1, at, p.TraceID, cmd)
}

func command(p Payout) (contract.TransferRequested, error) {
	meta := map[string]any{}
	if len(p.Metadata) > 0 {
		m, err := decodeObject(p.Metadata)
		if err != nil {
			return contract.TransferRequested{}, fmt.Errorf("metadata: %w", err)
		}
		meta = m
	}
	meta["core_transaction_id"] = p.DebitTransactionID
	b, err := json.Marshal(meta)
	if err != nil {
		return contract.TransferRequested{}, err
	}
	var origin *contract.Origin
	o := contract.Origin{ClientID: p.ClientID, ServiceClass: p.ServiceClass}
	if p.RoutingHint != "" {
		o.RoutingHint = &contract.RoutingHint{PreferBankMiddleware: p.RoutingHint}
	}
	if !o.Empty() {
		origin = &o
	}
	return contract.TransferRequested{Command: contract.CommandDoTransfer, TransferID: p.TransferID,
		Amount:      contract.AmountOf(ledger.Money{Amount: p.Amount, Currency: p.Currency}),
		Beneficiary: p.Beneficiary, RequestedAt: p.CreatedAt.UTC().Truncate(time.Millisecond), Metadata: b, Origin: origin}, nil
}

// ackNamespace derives an ack's event id from its result's: a redelivered
// result yields the same ack, which the outbox stores once and MOM
// deduplicates.
var ackNamespace = uuid.MustParse("6f1c8e2a-3b4d-5e6f-8a9b-0c1d2e3f4a5b")

// Ack is the core's acknowledgement of p's applied result (T§3.4): the
// debit for SUCCEEDED (DEBIT_FINAL), the void for RELEASED (VOID).
func Ack(p Payout, at time.Time) (contract.Envelope, error) {
	a := contract.TransferAcknowledged{TransferID: p.TransferID, ResultEventID: p.ResultEventID}
	switch p.Stage {
	case StageSucceeded:
		a.CoreEntry, a.CoreTransactionID = contract.CoreEntryDebitFinal, p.DebitTransactionID
	case StageReleased:
		a.CoreEntry, a.CoreTransactionID = contract.CoreEntryVoid, p.VoidTransactionID
	default:
		return contract.Envelope{}, fmt.Errorf("payout: no ack for stage %s", p.Stage)
	}
	e, err := contract.NewEvent(contract.EventTransferAcknowledged, contract.StreamTransfer, p.TransferID, 2, at, p.TraceID, a)
	if err != nil {
		return contract.Envelope{}, err
	}
	e.EventID = uuid.NewSHA1(ackNamespace, []byte(p.ResultEventID)).String()
	return e, nil
}

// Verdict is what a ledger-api answer means for a payout.
type Verdict int

const (
	Settled  Verdict = iota + 1 // the debit is SETTLED: send the command
	Refused                     // the core refused it, finally: no money moved
	Retry                       // not decided yet, or no answer: retry with the same key
	Rejected                    // a bug or misconfiguration: keep retrying, and alert
)

func (v Verdict) String() string {
	return map[Verdict]string{Settled: "settled", Refused: "refused", Retry: "retry", Rejected: "rejected"}[v]
}

// refusals are the core's final refusals of a debit (TRD L§6.2), logged as
// their own payout.request reasons. Any other answer isn't taken as a
// decision: a 404 from a wrong PAYOUT_LEDGER_URL must not refuse payouts.
var refusals = map[string]bool{"insufficient_funds": true, "account_frozen": true, "account_not_found": true,
	"invalid_input": true, "currency_unsupported": true, "ledger_not_found": true}

// Classify maps ledger-api's answer to a debit (or the lack of one) to a
// verdict and its catalog reason ("" for Settled). The debit's key is
// deterministic, so retrying is always safe: the core replays a decided
// request and refuses to run one twice.
func Classify(a Answer, err error) (Verdict, string) {
	switch {
	case err != nil:
		return Retry, "ledger_unavailable"
	case a.HTTPStatus == 201:
		if a.TransactionID == "" || a.TransactionStatus != "SETTLED" {
			return Rejected, "invalid_response"
		}
		return Settled, ""
	case a.HTTPStatus == 202 || a.HTTPStatus == 409:
		return Retry, "ledger_pending"
	case (a.HTTPStatus == 400 || a.HTTPStatus == 404 || a.HTTPStatus == 422) && refusals[a.Code]:
		return Refused, a.Code
	case a.HTTPStatus >= 400 && a.HTTPStatus < 500 && a.HTTPStatus != 429:
		// 401/403 (the adapter's token or grant), idempotency_key_reused
		// (another debit holds this key: money may have moved under it), a
		// wrong URL's 404: none of them means "nothing happened".
		return Rejected, "core_rejected"
	}
	return Retry, "ledger_unavailable"
}
