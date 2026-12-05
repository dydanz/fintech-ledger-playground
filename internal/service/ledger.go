package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"fintech-ledger-playground/internal/idempotency"
	"fintech-ledger-playground/internal/ledger"
	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/repository"
)

const (
	maxReference = 64
	maxMetadata  = 4096
)

var (
	ErrAccountNotFound      = errors.New("account not found")
	ErrUserNotFound         = errors.New("user not found")
	ErrLedgerExists         = errors.New("account already has a ledger for this currency")
	ErrIdempotencyKeyReused = errors.New("idempotency key was already used with a different request")
	ErrRequestInProgress    = errors.New("a request with this idempotency key is still in progress")
	ErrTransactionNotFound  = errors.New("transaction not found")
	// ErrNotVoidable: another void of the original is in flight or settled.
	ErrNotVoidable = errors.New("transaction cannot be voided")

	// ErrIdempotencyKeyInvalid is a ValidationError the API reports as
	// idempotency_key_required (TRD §6.4).
	ErrIdempotencyKeyInvalid = &ValidationError{Msg: "Idempotency-Key header is required: 1-255 characters of [A-Za-z0-9._:-]"}
)

var (
	uuidPattern  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	tracePattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// LedgerStore is what LedgerService needs from the ledger repository.
type LedgerStore interface {
	InTx(ctx context.Context, timeout time.Duration, fn func(repository.LedgerTx) error) error
	GetAccount(ctx context.Context, id string) (repository.AccountRecord, error)
	GetAccountByUserID(ctx context.Context, userID string) (repository.AccountRecord, error)
	ListUserLedgers(ctx context.Context, accountID string) ([]repository.LedgerRecord, error)
	GetTransaction(ctx context.Context, id string) (repository.TransactionRecord, error)
	ListTransactions(ctx context.Context, q repository.TransactionQuery) ([]repository.TransactionRecord, error)
}

type LedgerConfig struct {
	Currencies       []string      // accepted currencies; the first is opened with every account
	MaxAmount        int64         // LEDGER_MAX_AMOUNT
	ProcessTimeout   time.Duration // LEDGER_PROCESS_TIMEOUT: bound on Tx1 and on Tx2
	IdempotencyTTL   time.Duration // IDEMPOTENCY_TTL
	OverdraftClients []string      // LEDGER_OVERDRAFT_CLIENTS: may set overdraft_limit > 0
	// Cache is the optional Redis fast path for idempotent replays (TRD
	// §7.1). nil means Postgres only; Postgres is always the authority.
	Cache idempotency.Cache
	// CacheRetry is how long the ledger stops calling Redis after a cache
	// call fails before it tries again (default 5 s).
	CacheRetry time.Duration
}

type LedgerService struct {
	store   LedgerStore
	cfg     LedgerConfig
	now     func() time.Time
	breaker *cacheBreaker
}

func NewLedgerService(store LedgerStore, cfg LedgerConfig) (*LedgerService, error) {
	if len(cfg.Currencies) == 0 {
		return nil, errors.New("ledger: at least one currency is required")
	}
	for _, c := range cfg.Currencies {
		if !ledger.ValidCurrency(c) {
			return nil, fmt.Errorf("ledger: invalid currency %q", c)
		}
	}
	if cfg.MaxAmount < 1 || cfg.MaxAmount > 1<<61 {
		return nil, errors.New("ledger: max amount must be between 1 and 2^61")
	}
	if cfg.ProcessTimeout <= 0 || cfg.IdempotencyTTL <= 0 {
		return nil, errors.New("ledger: process timeout and idempotency TTL must be positive")
	}
	if cfg.CacheRetry <= 0 {
		cfg.CacheRetry = defaultCacheRetry
	}
	return &LedgerService{store: store, cfg: cfg, now: time.Now, breaker: &cacheBreaker{retry: cfg.CacheRetry}}, nil
}

// EnsureSystemLedgers creates any missing double-entry counterparties
// (topup_clearing, settlement) for every configured currency. Migration 002
// seeds them for IDR only; ledger-api calls this at startup. It is safe to
// run concurrently from several replicas.
func (s *LedgerService) EnsureSystemLedgers(ctx context.Context) error {
	for _, currency := range s.cfg.Currencies {
		for _, code := range []string{ledger.CounterpartyTopupClearing, ledger.CounterpartySettlement} {
			err := s.store.InTx(ctx, s.cfg.ProcessTimeout, func(tx repository.LedgerTx) error {
				return tx.InsertLedger(ctx, repository.LedgerRecord{ID: ledger.NewID(), Kind: repository.LedgerSystem, Code: code, Currency: currency})
			})
			if errors.Is(err, repository.ErrLedgerExists) {
				continue
			}
			if err != nil {
				return fmt.Errorf("ensure system ledger %s/%s: %w", code, currency, err)
			}
			logger.FromContext(ctx).InfoContext(ctx, "system ledger created", "event", "ledger.account_open",
				"outcome", "success", "code", code, "currency", currency)
		}
	}
	return nil
}

// Request carries what every mutating call needs besides its own fields.
type Request struct {
	ClientID       string // authenticated internal caller
	IdempotencyKey string // raw header value; only its hash is stored
	RequestID      string // echoed in stored error bodies
	TraceID        string // 32 hex; written to every row
}

func (r Request) validate() error {
	switch {
	case r.ClientID == "":
		return &ValidationError{Msg: "client id is required"}
	case !idempotency.ValidKey(r.IdempotencyKey):
		return ErrIdempotencyKeyInvalid
	case !tracePattern.MatchString(r.TraceID):
		return &ValidationError{Msg: "trace id must be 32 lowercase hex characters"}
	}
	return nil
}

// --- reads (no events: the access log covers them) ---

// Account returns an account with its ledgers' committed balances.
func (s *LedgerService) Account(ctx context.Context, id string) (AccountView, error) {
	if !uuidPattern.MatchString(id) {
		return AccountView{}, ErrAccountNotFound
	}
	a, err := s.store.GetAccount(ctx, id)
	return s.accountView(ctx, a, err)
}

// AccountByUser returns the user's account (1:1).
func (s *LedgerService) AccountByUser(ctx context.Context, userID string) (AccountView, error) {
	if !uuidPattern.MatchString(userID) {
		return AccountView{}, ErrAccountNotFound
	}
	a, err := s.store.GetAccountByUserID(ctx, userID)
	return s.accountView(ctx, a, err)
}

func (s *LedgerService) accountView(ctx context.Context, a repository.AccountRecord, err error) (AccountView, error) {
	if errors.Is(err, repository.ErrNotFound) {
		return AccountView{}, ErrAccountNotFound
	}
	if err != nil {
		return AccountView{}, err
	}
	ledgers, err := s.store.ListUserLedgers(ctx, a.ID)
	if err != nil {
		return AccountView{}, err
	}
	return ToAccountView(a, ledgers), nil
}

// Transaction returns one transaction in its current state.
func (s *LedgerService) Transaction(ctx context.Context, id string) (TransactionView, error) {
	if !uuidPattern.MatchString(id) {
		return TransactionView{}, ErrTransactionNotFound
	}
	t, err := s.store.GetTransaction(ctx, id)
	if errors.Is(err, repository.ErrNotFound) {
		return TransactionView{}, ErrTransactionNotFound
	}
	if err != nil {
		return TransactionView{}, err
	}
	return ToTransactionView(t), nil
}

// --- account and ledger open ---

type OpenAccountCommand struct {
	Request
	UserID string
}

// OpenAccount opens the user's account with a ledger in the default currency
// (201), or returns the existing one (200): one user, one account.
func (s *LedgerService) OpenAccount(ctx context.Context, cmd OpenAccountCommand) (Response, error) {
	log := logger.FromContext(ctx)
	deny := func(reason string, err error) (Response, error) {
		log.WarnContext(ctx, "account open denied", "event", "ledger.account_open", "outcome", "denied",
			"reason", reason, "client_id", cmd.ClientID)
		return Response{}, err
	}
	if err := cmd.Request.validate(); err != nil {
		return deny("invalid_input", err)
	}
	if !uuidPattern.MatchString(cmd.UserID) {
		return deny("invalid_input", &ValidationError{Msg: "user_id must be a UUID"})
	}
	fp, err := idempotency.Fingerprint("account_open", "", map[string]string{"user_id": cmd.UserID})
	if err != nil {
		return Response{}, err
	}
	keyHash := idempotency.HashKey(cmd.IdempotencyKey)
	if resp, ok := s.cachedReplay(ctx, cmd.Request, keyHash, fp, "account_open"); ok {
		s.idempotencyOutcome(ctx, nil, resp, "account_open")
		return resp, nil
	}
	currency := s.cfg.Currencies[0]

	var resp Response
	var done repository.IdempotencyKey
	var opened repository.AccountRecord
	attempt := func() error {
		return s.store.InTx(ctx, s.cfg.ProcessTimeout, func(tx repository.LedgerTx) error {
			existing, err := tx.GetAccountByUserID(ctx, cmd.UserID)
			if err != nil && !errors.Is(err, repository.ErrNotFound) {
				return err
			}
			exists := err == nil
			accountID := ledger.NewID()
			if exists {
				accountID = existing.ID
			}
			if stored, err := s.claim(ctx, tx, cmd.Request, keyHash, fp, "account_open", accountID); err != nil || stored != nil {
				if stored != nil {
					done, resp = *stored, replayOf(*stored)
				}
				return err
			}

			status := http.StatusOK
			if !exists {
				status = http.StatusCreated
				ledgerID := ledger.NewID()
				if err := tx.InsertAccount(ctx, repository.AccountRecord{
					ID: accountID, UserID: cmd.UserID, Status: ledger.AccountStatusActive, Version: 2,
				}); err != nil {
					return err
				}
				if err := tx.InsertLedger(ctx, repository.LedgerRecord{
					ID: ledgerID, Kind: repository.LedgerUser, AccountID: accountID, Currency: currency,
				}); err != nil {
					return err
				}
				for i, p := range []ledger.Payload{
					ledger.AccountOpened{UserID: cmd.UserID},
					ledger.LedgerOpened{LedgerID: ledgerID, Currency: currency},
				} {
					if _, err := tx.AppendEvent(ctx, ledger.Event{StreamID: accountID, StreamVersion: int64(i + 1),
						AccountID: accountID, Payload: p, TraceID: cmd.TraceID}, ledgerID); err != nil {
						return err
					}
				}
			}
			acct, err := tx.LockAccount(ctx, accountID, repository.LockUpdate)
			if err != nil {
				return err
			}
			ledgers, err := tx.ListUserLedgers(ctx, accountID)
			if err != nil {
				return err
			}
			opened = acct
			if resp, err = marshalResponse(status, map[string]AccountView{"account": ToAccountView(acct, ledgers)}); err != nil {
				return err
			}
			done, err = tx.CompleteIdempotencyKey(ctx, cmd.ClientID, keyHash, resp.Status, resp.Body)
			return err
		})
	}

	err = attempt()
	if errors.Is(err, repository.ErrAccountExists) {
		// A concurrent open for the same user won; the retry finds and returns it.
		err = attempt()
	}
	switch {
	case errors.Is(err, repository.ErrUserNotFound):
		return deny("user_not_found", ErrUserNotFound)
	case s.idempotencyOutcome(ctx, err, resp, "account_open"):
		if err == nil {
			s.remember(ctx, done)
		}
		return resp, err
	case err != nil:
		log.ErrorContext(ctx, "account open failed", "event", "ledger.account_open", "outcome", "failure",
			"reason", "pg_error", "error", err, "client_id", cmd.ClientID)
		return Response{}, err
	}
	s.remember(ctx, done)
	log.InfoContext(ctx, "account opened", "event", "ledger.account_open", "outcome", "success",
		"account_id", opened.ID, "user_id", opened.UserID, "client_id", cmd.ClientID, "created", resp.Status == http.StatusCreated)
	return resp, nil
}

type OpenLedgerCommand struct {
	Request
	AccountID      string
	Currency       string
	OverdraftLimit int64
}

// OpenLedger adds a sub-ledger in another currency (201). Only clients in
// LEDGER_OVERDRAFT_CLIENTS may set an overdraft; for others it is forced to 0.
func (s *LedgerService) OpenLedger(ctx context.Context, cmd OpenLedgerCommand) (Response, error) {
	log := logger.FromContext(ctx)
	deny := func(reason string, err error) (Response, error) {
		log.WarnContext(ctx, "ledger open denied", "event", "ledger.account_open", "outcome", "denied",
			"reason", reason, "account_id", cmd.AccountID, "currency", cmd.Currency, "client_id", cmd.ClientID)
		return Response{}, err
	}
	if err := cmd.Request.validate(); err != nil {
		return deny("invalid_input", err)
	}
	if !uuidPattern.MatchString(cmd.AccountID) {
		return deny("account_not_found", ErrAccountNotFound)
	}
	if !slices.Contains(s.cfg.Currencies, cmd.Currency) {
		return deny("currency_unsupported", &ValidationError{Msg: "currency is not supported"})
	}
	if cmd.OverdraftLimit < 0 || cmd.OverdraftLimit > s.cfg.MaxAmount {
		return deny("invalid_input", &ValidationError{Msg: "overdraft_limit is out of range"})
	}
	if !slices.Contains(s.cfg.OverdraftClients, cmd.ClientID) {
		cmd.OverdraftLimit = 0
	}
	fp, err := idempotency.Fingerprint("ledger_open", cmd.AccountID,
		map[string]any{"currency": cmd.Currency, "overdraft_limit": cmd.OverdraftLimit})
	if err != nil {
		return Response{}, err
	}
	keyHash := idempotency.HashKey(cmd.IdempotencyKey)
	if resp, ok := s.cachedReplay(ctx, cmd.Request, keyHash, fp, "ledger_open"); ok {
		s.idempotencyOutcome(ctx, nil, resp, "ledger_open")
		return resp, nil
	}
	ledgerID := ledger.NewID()

	var resp Response
	var done repository.IdempotencyKey
	err = s.store.InTx(ctx, s.cfg.ProcessTimeout, func(tx repository.LedgerTx) error {
		acct, err := tx.LockAccount(ctx, cmd.AccountID, repository.LockUpdate)
		if err != nil {
			return err
		}
		if stored, err := s.claim(ctx, tx, cmd.Request, keyHash, fp, "ledger_open", ledgerID); err != nil || stored != nil {
			if stored != nil {
				done, resp = *stored, replayOf(*stored)
			}
			return err
		}
		if err := tx.InsertLedger(ctx, repository.LedgerRecord{ID: ledgerID, Kind: repository.LedgerUser,
			AccountID: acct.ID, Currency: cmd.Currency, OverdraftLimit: cmd.OverdraftLimit}); err != nil {
			return err
		}
		version := acct.Version + 1
		if _, err := tx.AppendEvent(ctx, ledger.Event{StreamID: acct.ID, StreamVersion: version, AccountID: acct.ID,
			Payload: ledger.LedgerOpened{LedgerID: ledgerID, Currency: cmd.Currency, OverdraftLimit: cmd.OverdraftLimit},
			TraceID: cmd.TraceID}, ledgerID); err != nil {
			return err
		}
		if err := tx.UpdateAccount(ctx, acct.ID, acct.Status, version); err != nil {
			return err
		}
		ledgers, err := tx.ListUserLedgers(ctx, acct.ID)
		if err != nil {
			return err
		}
		for _, l := range ledgers {
			if l.ID == ledgerID {
				if resp, err = marshalResponse(http.StatusCreated, map[string]LedgerView{"ledger": ToLedgerView(l)}); err != nil {
					return err
				}
			}
		}
		done, err = tx.CompleteIdempotencyKey(ctx, cmd.ClientID, keyHash, resp.Status, resp.Body)
		return err
	})
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return deny("account_not_found", ErrAccountNotFound)
	case errors.Is(err, repository.ErrLedgerExists):
		return deny("ledger_exists", ErrLedgerExists)
	case s.idempotencyOutcome(ctx, err, resp, "ledger_open"):
		if err == nil {
			s.remember(ctx, done)
		}
		return resp, err
	case err != nil:
		log.ErrorContext(ctx, "ledger open failed", "event", "ledger.account_open", "outcome", "failure",
			"reason", "pg_error", "error", err, "account_id", cmd.AccountID, "client_id", cmd.ClientID)
		return Response{}, err
	}
	s.remember(ctx, done)
	log.InfoContext(ctx, "ledger opened", "event", "ledger.account_open", "outcome", "success",
		"account_id", cmd.AccountID, "ledger_id", ledgerID, "currency", cmd.Currency, "client_id", cmd.ClientID)
	return resp, nil
}

// --- credit and debit ---

type MoneyCommand struct {
	Request
	AccountID    string
	Amount       int64
	Currency     string
	Counterparty string          // system ledger code; "" for the type's default
	Reference    string          // caller's reference; stored, never logged
	Metadata     json.RawMessage // JSON object ≤ 4 KiB; stored, never logged
}

// Credit adds funds (FR-01). It settles even on a frozen account (FR-09).
func (s *LedgerService) Credit(ctx context.Context, cmd MoneyCommand) (Response, error) {
	return s.submit(ctx, ledger.Credit, cmd)
}

// Debit deducts funds, failing with insufficient_funds below the floor
// (FR-02) or account_frozen on a frozen account (FR-09).
func (s *LedgerService) Debit(ctx context.Context, cmd MoneyCommand) (Response, error) {
	return s.submit(ctx, ledger.Debit, cmd)
}

func eventName(t ledger.TransactionType) string { return "ledger." + strings.ToLower(string(t)) }

// verb is the lower-case type: the idempotency operation, and the log
// message prefix ("credit settled", "debit denied").
func verb(t ledger.TransactionType) string { return strings.ToLower(string(t)) }

func (s *LedgerService) validateMoney(typ ledger.TransactionType, cmd *MoneyCommand) (reason string, err error) {
	if err := cmd.Request.validate(); err != nil {
		return "invalid_input", err
	}
	if !uuidPattern.MatchString(cmd.AccountID) {
		return "account_not_found", ErrAccountNotFound
	}
	if err := ledger.ValidateAmount(cmd.Amount, s.cfg.MaxAmount); err != nil {
		return "invalid_input", &ValidationError{Msg: fmt.Sprintf("amount must be an integer from 1 to %d", s.cfg.MaxAmount)}
	}
	if !slices.Contains(s.cfg.Currencies, cmd.Currency) {
		return "currency_unsupported", &ValidationError{Msg: "currency is not supported"}
	}
	if cmd.Counterparty == "" {
		cmd.Counterparty = ledger.DefaultCounterparty(typ)
	}
	if utf8.RuneCountInString(cmd.Reference) > maxReference {
		return "invalid_input", &ValidationError{Msg: fmt.Sprintf("reference must be at most %d characters", maxReference)}
	}
	if len(cmd.Metadata) > 0 {
		var obj map[string]any
		if len(cmd.Metadata) > maxMetadata || json.Unmarshal(cmd.Metadata, &obj) != nil || obj == nil {
			return "invalid_input", &ValidationError{Msg: fmt.Sprintf("metadata must be a JSON object of at most %d bytes", maxMetadata)}
		}
	}
	return "", nil
}

func (s *LedgerService) submit(ctx context.Context, typ ledger.TransactionType, cmd MoneyCommand) (Response, error) {
	p := pendingTx{typ: typ, req: cmd.Request, accountID: cmd.AccountID, amount: cmd.Amount, currency: cmd.Currency,
		reference: cmd.Reference, metadata: cmd.Metadata}
	if reason, err := s.validateMoney(typ, &cmd); err != nil {
		return p.deny(ctx, reason, err)
	}
	p.counterparty = cmd.Counterparty
	fp, err := idempotency.Fingerprint(verb(typ), cmd.AccountID, struct {
		Amount       int64           `json:"amount"`
		Currency     string          `json:"currency"`
		Counterparty string          `json:"counterparty"`
		Reference    string          `json:"reference,omitempty"`
		Metadata     json.RawMessage `json:"metadata,omitempty"`
	}{cmd.Amount, cmd.Currency, cmd.Counterparty, cmd.Reference, cmd.Metadata})
	if err != nil {
		return Response{}, err
	}
	p.fingerprint = fp
	// A cached replay answers a retry without touching Postgres.
	if resp, ok := s.replayCached(ctx, p); ok {
		return resp, nil
	}
	if _, err := s.store.GetAccount(ctx, cmd.AccountID); errors.Is(err, repository.ErrNotFound) {
		return p.deny(ctx, "account_not_found", ErrAccountNotFound)
	} else if err != nil {
		return p.fail(ctx, err)
	}
	return s.record(ctx, p)
}

// pendingTx is what Tx1 records for a credit, debit or void.
type pendingTx struct {
	typ          ledger.TransactionType
	req          Request
	accountID    string
	amount       int64
	currency     string
	counterparty string // system ledger code (credit/debit)
	original     *repository.TransactionRecord
	reference    string
	metadata     json.RawMessage
	fingerprint  string
}

func (p pendingTx) attrs(extra ...any) []any {
	a := []any{"event", eventName(p.typ), "account_id", p.accountID, "amount", p.amount,
		"currency", p.currency, "client_id", p.req.ClientID}
	if p.original != nil {
		a = append(a, "original_transaction_id", p.original.ID)
	}
	return append(a, extra...)
}

func (p pendingTx) deny(ctx context.Context, reason string, err error) (Response, error) {
	logger.FromContext(ctx).WarnContext(ctx, verb(p.typ)+" denied", p.attrs("outcome", "denied", "reason", reason)...)
	return Response{}, err
}

func (p pendingTx) fail(ctx context.Context, err error) (Response, error) {
	logger.FromContext(ctx).ErrorContext(ctx, verb(p.typ)+" failed", p.attrs("outcome", "failure", "reason", "pg_error", "error", err)...)
	return Response{}, err
}

// replayCached returns the cached response for a retry of p, if Redis has
// one with the same fingerprint (TRD §7.1).
func (s *LedgerService) replayCached(ctx context.Context, p pendingTx) (Response, bool) {
	resp, ok := s.cachedReplay(ctx, p.req, idempotency.HashKey(p.req.IdempotencyKey), p.fingerprint, verb(p.typ))
	if ok {
		s.idempotencyOutcome(ctx, nil, resp, verb(p.typ))
	}
	return resp, ok
}

// record runs Tx1 (claim the key, record the PENDING transaction) and then
// Tx2 on the request path.
func (s *LedgerService) record(ctx context.Context, p pendingTx) (Response, error) {
	keyHash := idempotency.HashKey(p.req.IdempotencyKey)
	txID := ledger.NewID()

	// Tx1: claim the key and record the request. Once this commits the request
	// is durable, and a client retry maps to the same transaction.
	var stored *repository.IdempotencyKey
	errUnknownCounterparty := errors.New("unknown counterparty")
	err := s.store.InTx(ctx, s.cfg.ProcessTimeout, func(tx repository.LedgerTx) error {
		var cp repository.LedgerRecord
		var err error
		if p.original != nil {
			cp, err = tx.GetLedger(ctx, p.original.CounterpartyLedgerID)
		} else {
			cp, err = tx.GetSystemLedger(ctx, p.counterparty, p.currency)
		}
		if errors.Is(err, repository.ErrNotFound) {
			return errUnknownCounterparty
		} else if err != nil {
			return err
		}
		if stored, err = s.claim(ctx, tx, p.req, keyHash, p.fingerprint, verb(p.typ), txID); err != nil || stored != nil {
			return err
		}
		rec := repository.TransactionRecord{
			ID: txID, AccountID: p.accountID, CounterpartyLedgerID: cp.ID, Type: p.typ, Status: ledger.StatusPending,
			Amount: p.amount, Currency: p.currency, Reference: p.reference, Metadata: p.metadata,
			RequestedBy: p.req.ClientID, Version: 1, TraceID: p.req.TraceID,
		}
		requested := ledger.TransactionRequested{Type: p.typ, Amount: p.amount, Currency: p.currency,
			Counterparty: cp.Code, Reference: p.reference, RequestedBy: p.req.ClientID}
		if p.original != nil {
			rec.OriginalTransactionID, requested.OriginalTransactionID = p.original.ID, p.original.ID
		}
		if err := tx.InsertTransaction(ctx, rec); err != nil {
			return err
		}
		_, err = tx.AppendEvent(ctx, ledger.Event{StreamID: txID, StreamVersion: 1, AccountID: p.accountID,
			Payload: requested, TraceID: p.req.TraceID}, "")
		return err
	})
	var resp Response
	if stored != nil {
		resp = replayOf(*stored)
	}
	switch {
	case errors.Is(err, errUnknownCounterparty):
		return p.deny(ctx, "invalid_input", &ValidationError{Msg: "counterparty is not a system ledger for this currency"})
	case errors.Is(err, repository.ErrVoidExists):
		// Another void of the original is in flight or settled.
		return p.deny(ctx, "not_voidable", ErrNotVoidable)
	case s.idempotencyOutcome(ctx, err, resp, verb(p.typ)):
		if err == nil {
			s.remember(ctx, *stored) // backfill the cache from Postgres
		}
		return resp, err
	case errors.Is(err, repository.ErrCommitUnknown):
		// Tx1 may have committed. If it did, the transaction is PENDING: the
		// sweeper completes it, and a retry with the same key finds it.
		logger.FromContext(ctx).ErrorContext(ctx, verb(p.typ)+" commit outcome unknown", p.attrs("outcome", "failure",
			"reason", "commit_unknown", "error", err, "transaction_id", txID)...)
		return Response{}, err
	case err != nil:
		return p.fail(ctx, err)
	}

	// Tx2 on the request path. If it doesn't finish, the request stays PENDING
	// (it's durable) and the sweeper completes it; the client gets 202.
	resp, err = s.Process(ctx, ProcessInput{TransactionID: txID, ClientID: p.req.ClientID, KeyHash: keyHash, RequestID: p.req.RequestID})
	if err != nil {
		reason := "tx2_error"
		if errors.Is(err, repository.ErrTimeout) {
			reason = "tx2_timeout"
		}
		logger.FromContext(ctx).ErrorContext(ctx, verb(p.typ)+" deferred to recovery", p.attrs("outcome", "partial", "reason", reason,
			"error", err, "transaction_id", txID)...)
		return s.pendingResponse(ctx, txID, p)
	}
	return resp, nil
}

// pendingResponse is the 202 for a request whose Tx1 committed but whose
// Tx2 did not. It is not stored: the stored response is written when the
// transaction reaches a terminal state.
func (s *LedgerService) pendingResponse(ctx context.Context, txID string, p pendingTx) (Response, error) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	t, err := s.store.GetTransaction(rctx, txID)
	if err != nil {
		t = repository.TransactionRecord{ID: txID, AccountID: p.accountID, Type: p.typ, Status: ledger.StatusPending,
			Amount: p.amount, Currency: p.currency, Reference: p.reference, TraceID: p.req.TraceID, CreatedAt: s.now()}
		if p.original != nil {
			t.OriginalTransactionID = p.original.ID
		}
	}
	return renderTransaction(t, p.req.RequestID)
}

// --- void ---

type VoidCommand struct {
	Request
	TransactionID string // the original
	Reason        string // why; stored as the void's reference, never logged
}

// Void reverses a SETTLED credit or debit in full (FR-04) with a new VOID
// transaction whose journal lines negate the original's (TRD §4.3). The
// original becomes VOIDED. A void that would breach the floor fails with
// insufficient_funds, and voids are allowed on frozen accounts (TRD §16 Q3).
func (s *LedgerService) Void(ctx context.Context, cmd VoidCommand) (Response, error) {
	p := pendingTx{typ: ledger.Void, req: cmd.Request, reference: cmd.Reason}
	if err := cmd.Request.validate(); err != nil {
		return p.deny(ctx, "invalid_input", err)
	}
	if n := utf8.RuneCountInString(cmd.Reason); n < 1 || n > maxReference {
		return p.deny(ctx, "invalid_input", &ValidationError{Msg: fmt.Sprintf("reason is required, at most %d characters", maxReference)})
	}
	if !uuidPattern.MatchString(cmd.TransactionID) {
		return p.deny(ctx, "transaction_not_found", ErrTransactionNotFound)
	}
	fp, err := idempotency.Fingerprint("void", cmd.TransactionID, map[string]string{"reason": cmd.Reason})
	if err != nil {
		return Response{}, err
	}
	p.fingerprint = fp
	if resp, ok := s.replayCached(ctx, p); ok {
		return resp, nil
	}
	orig, err := s.store.GetTransaction(ctx, cmd.TransactionID)
	if errors.Is(err, repository.ErrNotFound) {
		return p.deny(ctx, "transaction_not_found", ErrTransactionNotFound)
	} else if err != nil {
		return p.fail(ctx, err)
	}
	// Whether the original can still be voided is decided in Tx2 under its
	// row lock; a FAILED VOID records the attempt.
	p.original, p.accountID, p.amount, p.currency = &orig, orig.AccountID, orig.Amount, orig.Currency
	return s.record(ctx, p)
}

// ProcessInput identifies a PENDING transaction and the idempotency key whose
// stored response Tx2 completes.
type ProcessInput struct {
	TransactionID string
	ClientID      string
	KeyHash       string // "" if the key is gone (the sweeper still completes the transaction)
	RequestID     string
	// Expire fails the transaction with processing_timeout instead of
	// deciding it: the sweeper's last resort past LEDGER_PENDING_MAX_AGE.
	Expire bool
}

// Process is Tx2 (TRD §7.1), the single implementation shared by the request
// path and the P2 sweeper. Lock order: transaction → account → ledger. It
// logs the terminal outcome after commit, exactly once.
func (s *LedgerService) Process(ctx context.Context, in ProcessInput) (Response, error) {
	resp, _, err := s.process(ctx, in)
	return resp, err
}

// process is Process, also returning the record it moved to a terminal
// state; final.ID is empty when the transaction was already terminal.
func (s *LedgerService) process(ctx context.Context, in ProcessInput) (resp Response, final repository.TransactionRecord, err error) {
	var (
		done    repository.IdempotencyKey
		already bool
	)
	// finish renders the terminal response and stores it with the key.
	finish := func(tx repository.LedgerTx) error {
		var err error
		if resp, err = renderTransaction(final, in.RequestID); err != nil || in.KeyHash == "" {
			return err
		}
		done, err = tx.CompleteIdempotencyKey(ctx, in.ClientID, in.KeyHash, resp.Status, resp.Body)
		return err
	}
	err = s.store.InTx(ctx, s.cfg.ProcessTimeout, func(tx repository.LedgerTx) error {
		rec, err := tx.LockTransaction(ctx, in.TransactionID)
		if err != nil {
			return err
		}
		if rec.Status != ledger.StatusPending {
			// Another worker finished it; report its outcome without re-logging.
			already, final = true, rec
			resp, err = renderTransaction(rec, in.RequestID)
			return err
		}
		if in.Expire {
			// Still through PROCESSING (TRD §7.5); no balance is read or changed.
			for i, p := range []ledger.Payload{ledger.TransactionProcessing{},
				ledger.TransactionFailed{Reason: ledger.ReasonProcessingTimeout}} {
				if _, err := tx.AppendEvent(ctx, ledger.Event{StreamID: rec.ID, StreamVersion: rec.Version + int64(i) + 1,
					AccountID: rec.AccountID, Payload: p, TraceID: rec.TraceID}, ""); err != nil {
					return err
				}
			}
			if final, err = tx.UpdateTransaction(ctx, repository.TransactionUpdate{ID: rec.ID, Status: ledger.StatusFailed,
				FailureReason: ledger.ReasonProcessingTimeout, Version: rec.Version + 2}); err != nil {
				return err
			}
			return finish(tx)
		}
		acct, err := tx.LockAccount(ctx, rec.AccountID, repository.LockShare)
		if err != nil {
			return err
		}
		l, err := tx.LockUserLedger(ctx, rec.AccountID, rec.Currency)
		found := err == nil
		if err != nil && !errors.Is(err, repository.ErrNotFound) {
			return err
		}
		// A void locks its original last: transaction → account → ledger → original.
		var orig *repository.TransactionRecord
		if rec.Type == ledger.Void {
			o, err := tx.LockTransaction(ctx, rec.OriginalTransactionID)
			if err != nil {
				return err
			}
			orig = &o
		}

		version := rec.Version
		appendEvent := func(p ledger.Payload) error {
			version++
			_, err := tx.AppendEvent(ctx, ledger.Event{StreamID: rec.ID, StreamVersion: version, AccountID: rec.AccountID,
				Payload: p, TraceID: rec.TraceID}, l.ID)
			return err
		}
		if err := appendEvent(ledger.TransactionProcessing{LedgerID: l.ID}); err != nil {
			return err
		}
		d, err := ledger.Decide(ledger.DecideInput{
			Tx: ledger.Transaction{ID: rec.ID, AccountID: rec.AccountID, Status: rec.Status, Version: rec.Version,
				Type: rec.Type, Amount: rec.Amount, Currency: rec.Currency},
			AccountStatus: acct.Status, LedgerFound: found, Balance: l.Balance, OverdraftLimit: l.OverdraftLimit,
			Original: domainTx(orig),
		})
		if err != nil {
			return err
		}

		update := repository.TransactionUpdate{ID: rec.ID, LedgerID: l.ID}
		if d.Settle {
			seq := l.LastSequence + 1
			user := repository.JournalLine{ID: ledger.NewID(), TransactionID: rec.ID, LedgerID: l.ID, Amount: d.Delta,
				Currency: rec.Currency, LedgerSequence: &seq, BalanceAfter: &d.BalanceAfter, TraceID: rec.TraceID}
			counter := repository.JournalLine{ID: ledger.NewID(), TransactionID: rec.ID, LedgerID: rec.CounterpartyLedgerID,
				Amount: -d.Delta, Currency: rec.Currency, TraceID: rec.TraceID}
			if err := tx.PostJournal(ctx, user, counter); err != nil {
				return err
			}
			if err := tx.UpdateLedgerBalance(ctx, l.ID, d.BalanceAfter, seq); err != nil {
				return err
			}
			if err := appendEvent(ledger.TransactionSettled{JournalEntryIDs: []string{user.ID, counter.ID},
				LedgerSequence: seq, BalanceAfter: d.BalanceAfter, Type: rec.Type, Amount: rec.Amount, Currency: rec.Currency,
				RequestedBy: rec.RequestedBy, OriginalTransactionID: rec.OriginalTransactionID}); err != nil {
				return err
			}
			update.Status, update.Settled = ledger.StatusSettled, true
			if orig != nil {
				if _, err := tx.AppendEvent(ctx, ledger.Event{StreamID: orig.ID, StreamVersion: orig.Version + 1,
					AccountID: orig.AccountID, Payload: ledger.TransactionVoided{VoidTransactionID: rec.ID},
					TraceID: rec.TraceID}, l.ID); err != nil {
					return err
				}
				if _, err := tx.UpdateTransaction(ctx, repository.TransactionUpdate{ID: orig.ID,
					Status: ledger.StatusVoided, Version: orig.Version + 1}); err != nil {
					return err
				}
			}
		} else {
			if err := appendEvent(ledger.TransactionFailed{Reason: d.Reason}); err != nil {
				return err
			}
			update.Status, update.FailureReason = ledger.StatusFailed, d.Reason
		}
		update.Version = version
		if final, err = tx.UpdateTransaction(ctx, update); err != nil {
			return err
		}
		if d.Settle {
			final.LedgerSequence, final.BalanceAfter = l.LastSequence+1, d.BalanceAfter
		}
		return finish(tx)
	})
	if err != nil {
		return Response{}, repository.TransactionRecord{}, err
	}
	if already {
		return resp, repository.TransactionRecord{}, nil
	}
	s.remember(ctx, done)
	logTerminal(ctx, final)
	return resp, final, nil
}

func logTerminal(ctx context.Context, t repository.TransactionRecord) {
	event := eventName(t.Type)
	attrs := []any{"event", event, "transaction_id", t.ID, "account_id", t.AccountID, "ledger_id", t.LedgerID,
		"amount", t.Amount, "currency", t.Currency, "client_id", t.RequestedBy}
	if t.OriginalTransactionID != "" {
		attrs = append(attrs, "original_transaction_id", t.OriginalTransactionID)
	}
	log := logger.FromContext(ctx)
	if t.Status == ledger.StatusSettled {
		log.InfoContext(ctx, verb(t.Type)+" settled", append(attrs, "outcome", "success",
			"ledger_sequence", t.LedgerSequence, "balance_after", t.BalanceAfter)...)
		return
	}
	if t.FailureReason == ledger.ReasonProcessingTimeout {
		// Ours, not the caller's: the sweeper gave up on it.
		log.ErrorContext(ctx, verb(t.Type)+" failed", append(attrs, "outcome", "failure", "reason", string(t.FailureReason))...)
		return
	}
	log.WarnContext(ctx, verb(t.Type)+" failed", append(attrs, "outcome", "denied", "reason", string(t.FailureReason))...)
}

// domainTx maps a locked projection row for Decide; nil stays nil.
func domainTx(r *repository.TransactionRecord) *ledger.Transaction {
	if r == nil {
		return nil
	}
	return &ledger.Transaction{ID: r.ID, AccountID: r.AccountID, Status: r.Status, Version: r.Version,
		Type: r.Type, Amount: r.Amount, Currency: r.Currency}
}

// --- idempotency ---

// claim takes the idempotency key for this request inside tx. It returns the
// completed row to replay, ErrIdempotencyKeyReused, ErrRequestInProgress, or
// (nil, nil) when the key is now ours.
func (s *LedgerService) claim(ctx context.Context, tx repository.LedgerTx, r Request, keyHash, fp, op, resourceID string) (*repository.IdempotencyKey, error) {
	ok, err := tx.InsertIdempotencyKey(ctx, repository.IdempotencyKey{ClientID: r.ClientID, KeyHash: keyHash,
		Fingerprint: fp, Operation: op, ResourceID: resourceID, ExpiresAt: s.now().Add(s.cfg.IdempotencyTTL)})
	if err != nil || ok {
		return nil, err
	}
	k, err := tx.GetIdempotencyKey(ctx, r.ClientID, keyHash)
	switch {
	case err != nil:
		return nil, err
	case k.Fingerprint != fp || k.Operation != op:
		return nil, ErrIdempotencyKeyReused
	case k.ResponseBody == nil:
		return nil, ErrRequestInProgress
	}
	return &k, nil
}

func replayOf(k repository.IdempotencyKey) Response {
	return Response{Status: k.ResponseStatus, Body: k.ResponseBody, Replayed: true}
}

// idempotencyOutcome logs ledger.idempotency for a replay or a key conflict
// and reports whether err/resp was one.
func (s *LedgerService) idempotencyOutcome(ctx context.Context, err error, resp Response, op string) bool {
	log := logger.FromContext(ctx)
	switch {
	case err == nil && resp.Replayed:
		source := "postgres"
		if resp.cached {
			source = "cache"
		}
		log.InfoContext(ctx, "idempotent replay", "event", "ledger.idempotency", "outcome", "success",
			"operation", op, "status", resp.Status, "source", source)
	case errors.Is(err, ErrIdempotencyKeyReused):
		log.WarnContext(ctx, "idempotency key reused", "event", "ledger.idempotency", "outcome", "denied",
			"reason", "key_reused", "operation", op)
	case errors.Is(err, ErrRequestInProgress):
		log.WarnContext(ctx, "idempotent request in progress", "event", "ledger.idempotency", "outcome", "denied",
			"reason", "in_progress", "operation", op)
	default:
		return false
	}
	return true
}

// cacheTimeout bounds each Redis call so a slow or unreachable Redis adds at
// most this much latency before the Postgres path takes over.
const cacheTimeout = 100 * time.Millisecond

// cachedReplay returns the cached response for a retry whose fingerprint and
// operation match. Anything else (miss, mismatch, Redis down) falls through
// to Postgres, which decides replay, 409 or 422.
func (s *LedgerService) cachedReplay(ctx context.Context, r Request, keyHash, fp, op string) (Response, bool) {
	if s.cfg.Cache == nil || !s.breaker.allow(s.now()) {
		return Response{}, false
	}
	cctx, cancel := context.WithTimeout(ctx, cacheTimeout)
	defer cancel()
	e, ok, err := s.cfg.Cache.Get(cctx, r.ClientID, keyHash)
	if err != nil {
		s.cacheFailed(ctx, "idempotency_get", err)
		return Response{}, false
	}
	s.cacheOK(ctx, "idempotency_get")
	if !ok || e.Fingerprint != fp || e.Operation != op {
		return Response{}, false
	}
	return Response{Status: e.Status, Body: e.Body, Replayed: true, cached: true}, true
}

// remember caches a completed response until its Postgres row expires. It is
// best effort and runs after commit, even if the client has gone away.
func (s *LedgerService) remember(ctx context.Context, k repository.IdempotencyKey) {
	if s.cfg.Cache == nil || k.ResponseBody == nil || !s.breaker.allow(s.now()) {
		return
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cacheTimeout)
	defer cancel()
	if err := s.cfg.Cache.Set(cctx, k.ClientID, k.KeyHash, idempotency.Entry{Fingerprint: k.Fingerprint,
		Operation: k.Operation, Status: k.ResponseStatus, Body: k.ResponseBody, ExpiresAt: k.ExpiresAt}); err != nil {
		s.cacheFailed(ctx, "idempotency_set", err)
		return
	}
	s.cacheOK(ctx, "idempotency_set")
}

// callReason maps a failed dependency call to dependency.call's fixed
// reasons: timeout, refused or unknown.
func callReason(err error) string {
	var netErr net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "refused"
	}
	return "unknown"
}

// cacheUnavailable logs the failure that opened the breaker; the cache is
// skipped for retryIn.
func cacheUnavailable(ctx context.Context, operation string, err error, retryIn time.Duration) {
	reason := callReason(err)
	logger.FromContext(ctx).WarnContext(ctx, "idempotency cache unavailable, using postgres", "event", "dependency.call",
		"outcome", "failure", "reason", reason, "dependency", "redis", "operation", operation, "error", err,
		"retry_in", retryIn.String())
}
