//go:build integration

package payout_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"fintech-ledger-playground/internal/api"
	"fintech-ledger-playground/internal/config"
	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/moneyout/contract"
	morepo "fintech-ledger-playground/internal/moneyout/repository"
	"fintech-ledger-playground/internal/outbox"
	"fintech-ledger-playground/internal/payout"
	"fintech-ledger-playground/internal/repository"
	"fintech-ledger-playground/internal/service"
	"fintech-ledger-playground/internal/testutil/pgtest"
	"fintech-ledger-playground/internal/token"
)

const (
	payoutToken   = "payout-test-token"
	paymentsToken = "payments-test-token"
	otherToken    = "other-test-token"
	traceHex      = "4bf92f3577b34da6a3ce929d0e0e4736"
)

// fault is what the proxy in front of ledger-api does to the next debit or void.
type fault string

const (
	faultNone        fault = ""
	faultLost503     fault = "debit made, answer replaced by 503"
	faultLostConn    fault = "debit made, connection dropped"
	faultPending     fault = "202 PENDING, not forwarded"
	faultInProgress  fault = "409 request_in_progress, not forwarded"
	faultUnreachable fault = "connection dropped, not forwarded"
)

type env struct {
	t      *testing.T
	ctx    context.Context
	pool   *pgxpool.Pool
	ledger *service.LedgerService
	svc    *payout.Service
	router *gin.Engine
	logs   *bytes.Buffer
	debits atomic.Int64 // debit requests that reached ledger-api
	voids  atomic.Int64 // void requests that reached ledger-api
	mu     sync.Mutex
	faults []fault
}

func newEnv(t *testing.T) *env {
	t.Helper()
	gin.SetMode(gin.TestMode)
	e := &env{t: t, pool: pgtest.NewWith(t, "migrations", "migrations/payout"), logs: &bytes.Buffer{}}
	log := logger.New(&syncWriter{w: e.logs}, slog.LevelDebug, "payout-adapter")
	e.ctx = logger.WithContext(context.Background(), log)

	store := repository.NewLedgerRepo(e.pool, outbox.DefaultTopic, nil)
	var err error
	e.ledger, err = service.NewLedgerService(store, service.LedgerConfig{Currencies: []string{"IDR", "USD"}, MaxAmount: 1_000_000_000_000,
		ProcessTimeout: 2 * time.Second, IdempotencyTTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.ledger.EnsureSystemLedgers(e.ctx); err != nil {
		t.Fatal(err)
	}
	core, err := api.NewLedgerRouter(api.LedgerDeps{Logger: logger.New(io.Discard, slog.LevelError, "ledger-api"), Ledger: e.ledger,
		Clients: api.NewClients([]config.ClientCredential{{ID: "payout", TokenHash: token.Hash(payoutToken), Operations: []string{"debit", "void", "read"}}}),
		Ready:   func(context.Context) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { e.serve(w, r, core) }))
	t.Cleanup(proxy.Close)

	pstore := payout.NewStore(e.pool)
	e.svc = payout.NewService(pstore, payout.NewHTTPLedger(proxy.URL, payoutToken, 2*time.Second),
		payout.Config{RetryBase: time.Millisecond, RetryMax: 5 * time.Millisecond, FirstRetry: 0,
			HintClients: []string{"payments"}}) // routing hints: payments is granted, other isn't (O4.4)
	e.router, err = payout.NewRouter(payout.Deps{Logger: log, Service: e.svc, Ready: pstore.Ping, Clients: []config.MoneyOutClient{
		{ID: "payments", TokenHash: token.Hash(paymentsToken)}, {ID: "other", TokenHash: token.Hash(otherToken)}}})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) serve(w http.ResponseWriter, r *http.Request, core http.Handler) {
	f := faultNone
	money := strings.HasSuffix(r.URL.Path, "/debits") || strings.HasSuffix(r.URL.Path, "/void")
	if money {
		e.mu.Lock()
		if len(e.faults) > 0 {
			f, e.faults = e.faults[0], e.faults[1:]
		}
		e.mu.Unlock()
	}
	forward := func() {
		if strings.HasSuffix(r.URL.Path, "/debits") {
			e.debits.Add(1)
		}
		if strings.HasSuffix(r.URL.Path, "/void") {
			e.voids.Add(1)
		}
		rec := httptest.NewRecorder()
		core.ServeHTTP(rec, r)
		if f == faultNone {
			for k, v := range rec.Header() {
				w.Header()[k] = v
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
		}
	}
	hangUp := func() {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	}
	switch f {
	case faultNone:
		forward()
	case faultLost503:
		forward()
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"code":"ledger_unavailable"}}`)
	case faultLostConn:
		forward()
		hangUp()
	case faultPending:
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"transaction":{"id":"`+uuid.NewString()+`","status":"PENDING"}}`)
	case faultInProgress:
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"error":{"code":"request_in_progress"}}`)
	case faultUnreachable:
		hangUp()
	}
}

func (e *env) inject(fs ...fault) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.faults = append(e.faults, fs...)
}

type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

func coreReq(client, key string) service.Request {
	return service.Request{ClientID: client, IdempotencyKey: key, RequestID: "req-1", TraceID: traceHex}
}

// account opens an account and credits it balance (IDR).
func (e *env) account(balance int64) string {
	e.t.Helper()
	var userID string
	if err := e.pool.QueryRow(e.ctx, `INSERT INTO users (email, password_hash) VALUES ($1, 'x') RETURNING id`,
		uuid.NewString()+"@x.io").Scan(&userID); err != nil {
		e.t.Fatal(err)
	}
	r, err := e.ledger.OpenAccount(e.ctx, service.OpenAccountCommand{Request: coreReq("onboarding", "open-"+userID), UserID: userID})
	if err != nil || r.Status != http.StatusCreated {
		e.t.Fatalf("open: %d %s %v", r.Status, r.Body, err)
	}
	var b struct {
		Account struct {
			ID string `json:"id"`
		} `json:"account"`
	}
	_ = json.Unmarshal(r.Body, &b)
	if balance > 0 {
		r, err = e.ledger.Credit(e.ctx, service.MoneyCommand{Request: coreReq("payments", "credit-"+userID), AccountID: b.Account.ID,
			Amount: balance, Currency: "IDR"})
		if err != nil || r.Status != http.StatusCreated {
			e.t.Fatalf("credit: %d %s %v", r.Status, r.Body, err)
		}
	}
	return b.Account.ID
}

func (e *env) request(acct string, amount int64) payout.Request {
	return payout.Request{ClientID: "payments", TransferID: uuid.NewString(), AccountID: acct, Amount: amount, Currency: "IDR",
		Beneficiary: contract.Beneficiary{BankCode: "014", AccountNo: "0201245681"}, Metadata: json.RawMessage(`{"remark":"rent"}`),
		TraceID: traceHex}
}

func (e *env) int(sql string, args ...any) int64 {
	e.t.Helper()
	var n int64
	if err := e.pool.QueryRow(e.ctx, sql, args...).Scan(&n); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func (e *env) balance(acct string) int64 {
	return e.int(`SELECT balance FROM ledger.ledgers WHERE account_id = $1 AND currency = 'IDR'`, acct)
}

func (e *env) clearing() int64 {
	return e.int(`SELECT coalesce(sum(j.amount), 0) FROM ledger.journal_entries j JOIN ledger.ledgers l ON l.id = j.ledger_id
		WHERE l.kind = 'SYSTEM' AND l.code = 'payout_clearing' AND l.currency = 'IDR'`)
}

func (e *env) commands(transferID string) []contract.TransferRequested {
	e.t.Helper()
	rows, err := e.pool.Query(e.ctx, `SELECT topic, msg_key, payload::text FROM payout.outbox WHERE msg_key = $1 AND topic = $2 ORDER BY id`,
		transferID, contract.TopicCommands)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []contract.TransferRequested
	for rows.Next() {
		var topic, key, payload string
		if err := rows.Scan(&topic, &key, &payload); err != nil {
			e.t.Fatal(err)
		}
		env, err := contract.DecodeEnvelope([]byte(payload))
		var cmd contract.TransferRequested
		if err == nil {
			err = env.DecodePayload(&cmd)
		}
		if err != nil || topic != contract.TopicCommands || key != transferID || env.EventType != contract.EventTransferRequested {
			e.t.Fatalf("outbox row: %s %s %s (%v)", topic, key, payload, err)
		}
		out = append(out, cmd)
	}
	return out
}

func (e *env) events(event string) []map[string]any {
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(e.logs.String()), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil && m["event"] == event {
			out = append(out, m)
		}
	}
	return out
}

func (e *env) wantEvent(event string, fields map[string]any) {
	e.t.Helper()
	for _, m := range e.events(event) {
		ok := true
		for k, v := range fields {
			if m[k] != v {
				ok = false
				break
			}
		}
		if ok {
			return
		}
	}
	e.t.Fatalf("no %s event with %v in:\n%s", event, fields, e.logs)
}

// The happy path (T§2.3 row 1): one debit into payout_clearing, with the
// transfer as its reference, and one do_transfer naming that debit.
func TestPayoutDebitsIntoClearingAndEnqueuesOneCommand(t *testing.T) {
	e := newEnv(t)
	acct := e.account(5_000_000)
	r := e.request(acct, 2_500_000)
	p, dup, err := e.svc.Request(e.ctx, r)
	if err != nil || dup || p.Stage != payout.StageRequested || p.DebitTransactionID == "" {
		t.Fatalf("payout = %+v, %v, %v", p, dup, err)
	}
	if e.balance(acct) != 2_500_000 || e.clearing() != 2_500_000 {
		t.Fatalf("balance %d, clearing %d", e.balance(acct), e.clearing())
	}
	var typ, status, ref, metaTransfer, cpCode string
	if err := e.pool.QueryRow(e.ctx, `SELECT t.type, t.status, t.reference, t.metadata->>'transfer_id', l.code
		FROM ledger.transactions t JOIN ledger.ledgers l ON l.id = t.counterparty_ledger_id WHERE t.id = $1`, p.DebitTransactionID).
		Scan(&typ, &status, &ref, &metaTransfer, &cpCode); err != nil {
		t.Fatal(err)
	}
	if typ != "DEBIT" || status != "SETTLED" || ref != r.TransferID || metaTransfer != r.TransferID || cpCode != "payout_clearing" {
		t.Fatalf("core debit: %s %s ref=%s meta=%s counterparty=%s", typ, status, ref, metaTransfer, cpCode)
	}
	cmds := e.commands(r.TransferID)
	if len(cmds) != 1 {
		t.Fatalf("commands = %d, want 1", len(cmds))
	}
	var meta map[string]string
	_ = json.Unmarshal(cmds[0].Metadata, &meta)
	if cmds[0].Validate() != nil || cmds[0].Amount.Value != "2500000.00" || meta["core_transaction_id"] != p.DebitTransactionID || meta["remark"] != "rent" {
		t.Fatalf("command = %+v %s", cmds[0], cmds[0].Metadata)
	}
	e.wantEvent("payout.request", map[string]any{"outcome": "success", "stage": "REQUESTED", "transfer_id": r.TransferID,
		"core_transaction_id": p.DebitTransactionID, "level": "info"})
	if strings.Contains(e.logs.String(), "0201245681") || strings.Contains(e.logs.String(), "rent") {
		t.Fatal("a log line carries the beneficiary account or the caller's metadata")
	}

	// The relay reads it through MOM's outbox repo, unchanged.
	pending, err := morepo.NewOutboxRepoTable(e.pool, "payout.outbox").Unpublished(e.ctx, 10)
	if err != nil || len(pending) != 1 || pending[0].Topic != contract.TopicCommands || pending[0].Key != r.TransferID ||
		pending[0].Headers["event_type"] != contract.EventTransferRequested {
		t.Fatalf("relay view: %+v %v", pending, err)
	}

	// A retry replays: no second debit, no second command.
	p2, dup, err := e.svc.Request(e.ctx, r)
	if err != nil || !dup || p2.Stage != payout.StageRequested || p2.DebitTransactionID != p.DebitTransactionID ||
		len(e.commands(r.TransferID)) != 1 || e.debits.Load() != 1 {
		t.Fatalf("retry: %+v %v %v, debits %d", p2, dup, err, e.debits.Load())
	}
	e.wantEvent("payout.request", map[string]any{"outcome": "success", "duplicate": true, "stage": "REQUESTED"})
}

// Plan 5.1: insufficient funds gives no command (T§2.3: "ends it here").
func TestInsufficientFundsSendsNoCommand(t *testing.T) {
	e := newEnv(t)
	acct := e.account(100)
	r := e.request(acct, 1_000)
	p, _, err := e.svc.Request(e.ctx, r)
	if err != nil || p.Stage != payout.StageRefused || p.RefusalStatus != 422 || p.RefusalCode != "insufficient_funds" {
		t.Fatalf("payout = %+v, %v", p, err)
	}
	if n := len(e.commands(r.TransferID)); n != 0 || e.balance(acct) != 100 || e.clearing() != 0 {
		t.Fatalf("commands %d, balance %d, clearing %d", n, e.balance(acct), e.clearing())
	}
	e.wantEvent("payout.request", map[string]any{"outcome": "denied", "reason": "insufficient_funds", "stage": "REFUSED", "level": "warn"})

	// Topping up doesn't turn a refused payout into a debit: the caller's
	// retry replays the refusal; a new payout needs a new transfer_id.
	e.account(0)
	if _, err := e.ledger.Credit(e.ctx, service.MoneyCommand{Request: coreReq("payments", "topup-"+acct), AccountID: acct, Amount: 5_000, Currency: "IDR"}); err != nil {
		t.Fatal(err)
	}
	p, dup, err := e.svc.Request(e.ctx, r)
	if err != nil || !dup || p.Stage != payout.StageRefused || len(e.commands(r.TransferID)) != 0 || e.debits.Load() != 1 {
		t.Fatalf("retry after top-up: %+v %v %v, debits %d", p, dup, err, e.debits.Load())
	}
}

func TestFrozenAccountSendsNoCommand(t *testing.T) {
	e := newEnv(t)
	acct := e.account(5_000)
	if _, err := e.ledger.Freeze(e.ctx, service.FreezeCommand{Request: coreReq("fraud-engine", "freeze-"+acct), AccountID: acct,
		Reason: "test", Rule: "topup_velocity"}); err != nil {
		t.Fatal(err)
	}
	r := e.request(acct, 1_000)
	p, _, err := e.svc.Request(e.ctx, r)
	if err != nil || p.Stage != payout.StageRefused || p.RefusalCode != "account_frozen" || len(e.commands(r.TransferID)) != 0 {
		t.Fatalf("payout = %+v, %v", p, err)
	}
}

// Plan 5.1: a retry after a 503 makes one debit. Every way the first answer
// can be lost or undecided ends in exactly one debit and one command, once
// the resume job retries with the same key.
func TestRetryAfterUndecidedDebitMakesOneDebit(t *testing.T) {
	for _, f := range []fault{faultLost503, faultLostConn, faultPending, faultInProgress, faultUnreachable} {
		t.Run(string(f), func(t *testing.T) {
			e := newEnv(t)
			acct := e.account(5_000_000)
			r := e.request(acct, 2_500_000)
			e.inject(f)
			p, _, err := e.svc.Request(e.ctx, r)
			if err != nil || p.Stage != payout.StageDebiting || len(e.commands(r.TransferID)) != 0 {
				t.Fatalf("first attempt: %+v %v", p, err)
			}
			reason := map[fault]string{faultPending: "ledger_pending", faultInProgress: "ledger_pending"}[f]
			if reason == "" {
				reason = "ledger_unavailable"
			}
			e.wantEvent("payout.request", map[string]any{"outcome": "failure", "reason": reason, "stage": "DEBITING", "level": "warn"})

			time.Sleep(20 * time.Millisecond) // past the retry delay
			if err := e.svc.Resume(e.ctx); err != nil {
				t.Fatal(err)
			}
			p, err = e.svc.Get(e.ctx, r.TransferID)
			if err != nil || p.Stage != payout.StageRequested {
				t.Fatalf("after resume: %+v %v", p, err)
			}
			if n := e.int(`SELECT count(*) FROM ledger.transactions WHERE reference = $1`, r.TransferID); n != 1 {
				t.Fatalf("core transactions for the transfer = %d, want 1", n)
			}
			if len(e.commands(r.TransferID)) != 1 || e.balance(acct) != 2_500_000 || e.clearing() != 2_500_000 {
				t.Fatalf("commands %d, balance %d, clearing %d", len(e.commands(r.TransferID)), e.balance(acct), e.clearing())
			}
			if err := e.svc.Resume(e.ctx); err != nil || len(e.commands(r.TransferID)) != 1 {
				t.Fatalf("a second resume: %v, commands %d", err, len(e.commands(r.TransferID)))
			}
		})
	}
}

// The resume job keeps a payout DEBITING, never REFUSED, while ledger-api
// rejects the adapter itself (a token or grant mistake): the money may still
// move once the configuration is fixed.
func TestRejectedByLedgerStaysDebiting(t *testing.T) {
	e := newEnv(t)
	acct := e.account(5_000)
	pstore := payout.NewStore(e.pool)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"code":"unauthorized"}}`)
	}))
	defer srv.Close()
	bad := payout.NewService(pstore, payout.NewHTTPLedger(srv.URL, "wrong", time.Second), payout.Config{RetryBase: time.Millisecond, RetryMax: time.Millisecond})
	r := e.request(acct, 1_000)
	p, _, err := bad.Request(e.ctx, r)
	if err != nil || p.Stage != payout.StageDebiting || p.DebitAttempts != 1 {
		t.Fatalf("payout = %+v, %v", p, err)
	}
	e.wantEvent("payout.request", map[string]any{"outcome": "failure", "reason": "core_rejected", "level": "error", "http_status": 401.0})
	time.Sleep(5 * time.Millisecond)
	if err := e.svc.Resume(e.ctx); err != nil {
		t.Fatal(err)
	}
	if p, _ := e.svc.Get(e.ctx, r.TransferID); p.Stage != payout.StageRequested || len(e.commands(r.TransferID)) != 1 {
		t.Fatalf("after the fix: %+v", p)
	}
}

// Many concurrent retries of one payout, and the resume job at the same
// time, still make one debit and one command.
func TestConcurrentRequestsMakeOneDebitAndOneCommand(t *testing.T) {
	e := newEnv(t)
	acct := e.account(5_000_000)
	r := e.request(acct, 1_000_000)
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if i%4 == 0 {
				errs <- e.svc.Resume(e.ctx)
				return
			}
			_, _, err := e.svc.Request(e.ctx, r)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	// Some attempts may have seen 409 request_in_progress: let the resume job finish.
	for i := 0; i < 50; i++ {
		if p, _ := e.svc.Get(e.ctx, r.TransferID); p.Stage == payout.StageRequested {
			break
		}
		time.Sleep(10 * time.Millisecond)
		_ = e.svc.Resume(e.ctx)
	}
	if n := e.int(`SELECT count(*) FROM ledger.transactions WHERE reference = $1`, r.TransferID); n != 1 ||
		len(e.commands(r.TransferID)) != 1 || e.balance(acct) != 4_000_000 {
		t.Fatalf("core transactions %d, commands %d, balance %d", n, len(e.commands(r.TransferID)), e.balance(acct))
	}
}

func TestReusedTransferIDWithAnotherBodyConflicts(t *testing.T) {
	e := newEnv(t)
	acct := e.account(5_000_000)
	r := e.request(acct, 1_000)
	if _, _, err := e.svc.Request(e.ctx, r); err != nil {
		t.Fatal(err)
	}
	r.Amount = 2_000
	if _, _, err := e.svc.Request(e.ctx, r); !errors.Is(err, payout.ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
	e.wantEvent("payout.request", map[string]any{"outcome": "denied", "reason": "conflict", "level": "warn"})
	if e.debits.Load() != 1 || len(e.commands(r.TransferID)) != 1 || e.balance(acct) != 4_999_000 {
		t.Fatalf("debits %d, balance %d", e.debits.Load(), e.balance(acct))
	}
}

func (e *env) http(method, path, tok, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	return w
}

func jsonField(t *testing.T, w *httptest.ResponseRecorder, path ...string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatalf("not JSON: %s", w.Body)
	}
	for _, p := range path {
		m, _ := v.(map[string]any)
		v = m[p]
	}
	return v
}

func TestPayoutAPI(t *testing.T) {
	e := newEnv(t)
	acct := e.account(5_000)
	id := uuid.NewString()
	body := func(amount string) string {
		return `{"transfer_id":"` + id + `","account_id":"` + acct + `","amount":` + amount +
			`,"currency":"IDR","beneficiary":{"bank_code":"014","account_no":"0201245681"}}`
	}

	if w := e.http("POST", "/internal/v1/payouts", "", body("1000")); w.Code != 401 {
		t.Fatalf("no token: %d", w.Code)
	}
	e.wantEvent("payout.client_auth", map[string]any{"outcome": "denied", "reason": "missing_token"})
	if w := e.http("POST", "/internal/v1/payouts", "nope", body("1000")); w.Code != 401 {
		t.Fatalf("bad token: %d", w.Code)
	}
	e.wantEvent("payout.client_auth", map[string]any{"outcome": "denied", "reason": "invalid_token"})

	for name, b := range map[string]string{
		"float amount":  body("1000.5"),
		"string amount": body(`"1000"`),
		"unknown field": strings.Replace(body("1000"), `"currency"`, `"rail":"BIFAST","currency"`, 1),
		"two objects":   body("1000") + body("1000"),
		"zero amount":   body("0"),
	} {
		if w := e.http("POST", "/internal/v1/payouts", paymentsToken, b); w.Code != 400 || jsonField(t, w, "error", "code") != "invalid_input" {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
	}

	w := e.http("POST", "/internal/v1/payouts", paymentsToken, body("1000"))
	if w.Code != 201 || jsonField(t, w, "payout", "stage") != "REQUESTED" || jsonField(t, w, "payout", "core_transaction_id") == nil ||
		strings.Contains(w.Body.String(), "0201245681") {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	if w := e.http("POST", "/internal/v1/payouts", paymentsToken, body("1000")); w.Code != 201 {
		t.Fatalf("replay: %d %s", w.Code, w.Body)
	}
	if w := e.http("POST", "/internal/v1/payouts", paymentsToken, body("2000")); w.Code != 409 || jsonField(t, w, "error", "code") != "transfer_id_reused" {
		t.Fatalf("conflict: %d %s", w.Code, w.Body)
	}
	if w := e.http("GET", "/internal/v1/payouts/"+id, paymentsToken, ""); w.Code != 200 || jsonField(t, w, "payout", "transfer_id") != id {
		t.Fatalf("get: %d %s", w.Code, w.Body)
	}
	if w := e.http("GET", "/internal/v1/payouts/"+id, otherToken, ""); w.Code != 404 {
		t.Fatalf("another client's payout: %d %s", w.Code, w.Body)
	}

	// The core's refusal reaches the caller as the core gave it.
	id = uuid.NewString()
	if w := e.http("POST", "/internal/v1/payouts", paymentsToken, body("1000000")); w.Code != 422 || jsonField(t, w, "error", "code") != "insufficient_funds" {
		t.Fatalf("refusal: %d %s", w.Code, w.Body)
	}
	if w := e.http("GET", "/internal/v1/payouts/"+id, paymentsToken, ""); w.Code != 200 || jsonField(t, w, "payout", "stage") != "REFUSED" ||
		jsonField(t, w, "refusal", "code") != "insufficient_funds" {
		t.Fatalf("get refused: %d %s", w.Code, w.Body)
	}

	// Undecided: 202 with where to look. Twice: net/http resends a keyed
	// request once on a reused connection.
	id = uuid.NewString()
	e.inject(faultUnreachable, faultUnreachable)
	if w := e.http("POST", "/internal/v1/payouts", paymentsToken, body("1000")); w.Code != 202 || w.Header().Get("Location") != "/internal/v1/payouts/"+id ||
		jsonField(t, w, "payout", "stage") != "DEBITING" {
		t.Fatalf("undecided: %d %s %v", w.Code, w.Body, w.Header())
	}
}

// The store's compare-and-set: only a DEBITING payout moves, so two
// attempts that both saw the debit settle write one command between them,
// and a late refusal can't overwrite a requested payout.
func TestStoreMovesOnlyFromDebiting(t *testing.T) {
	e := newEnv(t)
	store := payout.NewStore(e.pool)
	r := e.request(uuid.NewString(), 1_000)
	p, created, err := store.Create(e.ctx, r, time.Minute)
	if err != nil || !created || p.Stage != payout.StageDebiting {
		t.Fatalf("create: %+v %v %v", p, created, err)
	}
	p.DebitTransactionID = uuid.NewString()
	cmd, err := payout.Command(p, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if moved, err := store.MarkRequested(e.ctx, r.TransferID, p.DebitTransactionID, cmd); !moved || err != nil {
		t.Fatalf("first MarkRequested: %v %v", moved, err)
	}
	cmd2, _ := payout.Command(p, time.Now())
	if moved, err := store.MarkRequested(e.ctx, r.TransferID, uuid.NewString(), cmd2); moved || err != nil {
		t.Fatalf("second MarkRequested: %v %v", moved, err)
	}
	if moved, err := store.MarkRefused(e.ctx, r.TransferID, 422, "insufficient_funds"); moved || err != nil {
		t.Fatalf("MarkRefused after requested: %v %v", moved, err)
	}
	got, _ := store.Get(e.ctx, r.TransferID)
	if got.Stage != payout.StageRequested || got.DebitTransactionID != p.DebitTransactionID || len(e.commands(r.TransferID)) != 1 {
		t.Fatalf("payout %+v, commands %d", got, len(e.commands(r.TransferID)))
	}
	if again, created, err := store.Create(e.ctx, r, time.Minute); created || err != nil || again.Stage != payout.StageRequested {
		t.Fatalf("create again: %+v %v %v", again, created, err)
	}
}

// An undecided debit is retried with growing delays, and not before: the
// resume job doesn't call ledger-api for a payout that isn't due.
func TestUndecidedDebitBacksOff(t *testing.T) {
	e := newEnv(t)
	acct := e.account(5_000)
	svc := payout.NewService(payout.NewStore(e.pool), payout.NewHTTPLedger("http://127.0.0.1:1", payoutToken, time.Second),
		payout.Config{RetryBase: time.Second, RetryMax: 4 * time.Second, FirstRetry: time.Hour})
	r := e.request(acct, 1_000)
	if _, _, err := svc.Request(e.ctx, r); err != nil {
		t.Fatal(err)
	}
	p, _ := svc.Get(e.ctx, r.TransferID)
	if wait := time.Until(p.NextAttemptAt); p.DebitAttempts != 1 || wait < 500*time.Millisecond || wait > 1500*time.Millisecond {
		t.Fatalf("after one attempt: attempts %d, next in %v", p.DebitAttempts, wait)
	}
	if err := svc.Resume(e.ctx); err != nil {
		t.Fatal(err)
	}
	if q, _ := svc.Get(e.ctx, r.TransferID); q.DebitAttempts != 1 {
		t.Fatalf("resumed before due: attempts %d", q.DebitAttempts)
	}
	if _, err := e.pool.Exec(e.ctx, `UPDATE payout.payouts SET next_attempt_at = now() WHERE transfer_id = $1`, r.TransferID); err != nil {
		t.Fatal(err)
	}
	if err := svc.Resume(e.ctx); err != nil {
		t.Fatal(err)
	}
	q, _ := svc.Get(e.ctx, r.TransferID)
	if wait := time.Until(q.NextAttemptAt); q.DebitAttempts != 2 || wait < 1500*time.Millisecond || wait > 2500*time.Millisecond {
		t.Fatalf("after two attempts: attempts %d, next in %v (want about 2s)", q.DebitAttempts, wait)
	}
}
