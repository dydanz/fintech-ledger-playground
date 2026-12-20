//go:build e2e

// Package moneyout_test is money-out's end-to-end suite: the 16 P§5 scenarios
// (spec/2026-11-25 PROMPT-money-out.md §5) against the whole stack in its own
// compose project. Run it with `make test-money-out-e2e`, which starts the
// project (deploy/e2e/money-out.yml), runs this package with -tags e2e, and
// tears it down; or, with E2E_STACK=kube, on the kind cluster with the ci
// overlays (make k8s-e2e-money-out; stack_test.go). The tests run in order
// and share the stack; each clears the simulators' faults before and after.
package moneyout_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"fintech-ledger-playground/internal/kafka"
	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/recon"
	"fintech-ledger-playground/internal/moneyout/signing"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

var (
	brokers   = []string{env("E2E_KAFKA", "127.0.0.1:19094")}
	momURL    = env("E2E_MOM_URL", "http://127.0.0.1:18085")
	payoutURL = env("E2E_PAYOUT_URL", "http://127.0.0.1:18087")
	ledgerURL = env("E2E_LEDGER_URL", "http://127.0.0.1:18081")
	simURL    = map[string]string{"a": "http://127.0.0.1:18191", "b": "http://127.0.0.1:18192", "c": "http://127.0.0.1:18193", "d": "http://127.0.0.1:18194"}
	bmwURL    = map[string]string{"a": "http://127.0.0.1:18181", "b": "http://127.0.0.1:18182", "c": "http://127.0.0.1:18183", "d": "http://127.0.0.1:18184"}
	// The dev tokens from .env.example (compose defaults).
	opsTok, payTok, onbTok = "dev-ops-token", "dev-payments-token", "dev-onboarding-token"
	suiteStart             = time.Now().Add(-time.Minute)
	// routingMode is the stack's MOM_ROUTING_MODE (orchestrator O2.3): the
	// suite runs in v1, shadow and active. Its default must be the one
	// deploy/e2e/money-out.yml gives MOM (active since the end of O2).
	routingMode = env("E2E_ROUTING_MODE", "active")
)

func TestMain(m *testing.M) {
	if err := stk.open(); err != nil {
		fmt.Fprintf(os.Stderr, "e2e: %v\n", err)
		os.Exit(1)
	}
	deadline := time.Now().Add(2 * time.Minute)
	for _, u := range []string{momURL + "/readyz", payoutURL + "/readyz", ledgerURL + "/readyz"} {
		for {
			resp, err := http.Get(u)
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					break
				}
			}
			if time.Now().After(deadline) {
				fmt.Fprintf(os.Stderr, "e2e: %s not ready; start the stack with make test-money-out-e2e (or make k8s-e2e-money-out)\n", u)
				stk.close()
				os.Exit(1)
			}
			time.Sleep(time.Second)
		}
	}
	code := m.Run()
	stk.close()
	os.Exit(code)
}

// must fails t when a stack operation (stack_test.go) does.
func must(t *testing.T, what string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func psql(t *testing.T, db, sql string) string {
	t.Helper()
	out, err := stk.psql(db, sql)
	if err != nil {
		t.Fatalf("psql %s: %v\n%s", sql, err, out)
	}
	return out
}

func call(t *testing.T, method, url, tok, key string, body any) (int, map[string]any) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, url, r)
	req.Header.Set("Content-Type", "application/json")
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	m := map[string]any{}
	_ = json.Unmarshal(raw, &m)
	return resp.StatusCode, m
}

// fault injects one simulator fault (internal/banksim README).
func fault(t *testing.T, bank string, f map[string]any) {
	t.Helper()
	if code, b := call(t, http.MethodPost, simURL[bank]+"/_sim/faults", "", "", f); code != http.StatusCreated {
		t.Fatalf("fault %v on %s: %d %v", f, bank, code, b)
	}
}

// clean clears every simulator's faults now and when t ends, and starts t
// with A's breaker CLOSED and no failure counted against it: scenarios that
// fail A on purpose don't trip it for the next.
func clean(t *testing.T) {
	t.Helper()
	clear := func() {
		for _, u := range simURL {
			req, _ := http.NewRequest(http.MethodDelete, u+"/_sim/faults", nil)
			if resp, err := http.DefaultClient.Do(req); err == nil {
				resp.Body.Close()
			}
		}
	}
	clear()
	t.Cleanup(clear)
	for end := time.Now().Add(60 * time.Second); ; time.Sleep(time.Second) {
		b := breaker(t, "bank-middleware-a", "BIFAST")
		if b["state"] == "CLOSED" && b["consecutive_failures"] == 0.0 {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("A's breaker didn't settle: %v", b)
		}
		if b["state"] != "OPEN" { // CLOSED with failures counted, or HALF_OPEN: a success on A settles it
			id := uuid.NewString()
			produce(t, command(t, id, "1000.00", "022"))
			wait(t, id, 30, "SUCCEEDED", "FAILED")
		}
	}
}

func simCalls(t *testing.T, bank string) map[string]int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, simURL[bank]+"/_sim/calls", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out := map[string]int{}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return out
}

type attempt struct {
	AttemptNo      int       `json:"attempt_no"`
	BankMiddleware string    `json:"bank_middleware"`
	Rail           string    `json:"rail"`
	Status         string    `json:"status"`
	Reason         string    `json:"reason"`
	ReachedBank    bool      `json:"reached_bank"`
	ExpectedCost   *int64    `json:"expected_cost"`
	ActualFee      *int64    `json:"actual_fee"`
	FeeCurrency    string    `json:"fee_currency"`
	CreatedAt      time.Time `json:"created_at"` // claimed by the dispatcher
}

type view struct {
	Transfer struct {
		State             string          `json:"state"`
		Version           int64           `json:"version"`
		Amount            contract.Amount `json:"amount"`
		CoreAck           string          `json:"core_ack"`
		CoreAckEntry      string          `json:"core_ack_entry"`
		CoreTransactionID string          `json:"core_transaction_id"`
		ReviewReason      string          `json:"review_reason"`
		Routing           json.RawMessage `json:"routing"`
		Reroutes          json.RawMessage `json:"reroutes"`
		CreatedAt         time.Time       `json:"created_at"` // received
	} `json:"transfer"`
	Attempts []attempt `json:"attempts"`
}

func transferOf(t *testing.T, id string) (int, view) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, momURL+"/transfers/"+id, nil)
	req.Header.Set("Authorization", "Bearer "+opsTok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, view{}
	}
	defer resp.Body.Close()
	var v view
	_ = json.NewDecoder(resp.Body).Decode(&v)
	return resp.StatusCode, v
}

// wait polls until the transfer is in one of states.
func wait(t *testing.T, id string, secs int, states ...string) view {
	t.Helper()
	var v view
	for end := time.Now().Add(time.Duration(secs) * time.Second); time.Now().Before(end); time.Sleep(250 * time.Millisecond) {
		var code int
		if code, v = transferOf(t, id); code == http.StatusOK && slices.Contains(states, v.Transfer.State) {
			return v
		}
	}
	t.Fatalf("%s is %q after %ds, want %v; attempts %v", id, v.Transfer.State, secs, states, who(v))
	return v
}

// who is the attempts as "<bank>:<status>", e.g. a:FAILED.
func who(v view) []string {
	out := make([]string, len(v.Attempts))
	for i, a := range v.Attempts {
		out[i] = a.BankMiddleware[len(a.BankMiddleware)-1:] + ":" + a.Status
	}
	return out
}

// command is a do_transfer from the core (P§2.1).
func command(t *testing.T, id, amount, bank string) contract.Envelope {
	t.Helper()
	e, err := contract.NewEvent(contract.EventTransferRequested, contract.StreamTransfer, id, 1, time.Now(), strings.ReplaceAll(uuid.NewString(), "-", ""),
		contract.TransferRequested{Command: contract.CommandDoTransfer, TransferID: id, Amount: contract.Amount{Value: amount, Currency: "IDR"},
			Beneficiary: contract.Beneficiary{BankCode: bank, AccountNo: "0201245681"}, RequestedAt: time.Now().UTC(),
			Metadata: json.RawMessage(`{"core_transaction_id":"` + uuid.NewString() + `"}`)})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func produce(t *testing.T, envs ...contract.Envelope) {
	t.Helper()
	p, err := kafka.NewProducer(brokers, contract.TopicCommands)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	recs := make([]kafka.Record, len(envs))
	for i, e := range envs {
		b, _ := json.Marshal(e)
		recs[i] = kafka.Record{Topic: contract.TopicCommands, Key: e.StreamID, Value: b}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := p.Publish(ctx, recs); err != nil {
		t.Fatal(err)
	}
}

// send makes a transfer and waits for one of states.
func send(t *testing.T, amount, bank string, secs int, states ...string) (string, view) {
	t.Helper()
	id := uuid.NewString()
	produce(t, command(t, id, amount, bank))
	return id, wait(t, id, secs, states...)
}

// waitConsuming waits until MOM takes commands again after a SIGKILL: the
// killed consumers never left their groups, so the restarted ones get no
// partition until Kafka drops them, at the session timeout (45s by default,
// counted from Kafka's own restart if that came later).
func waitConsuming(t *testing.T) {
	t.Helper()
	start := time.Now()
	send(t, "1000.00", "022", 90, "SUCCEEDED", "FAILED")
	t.Logf("MOM consumed a command %s after it was sent", time.Since(start).Round(time.Second))
}

// events returns the envelopes on topic keyed by id since the suite started.
func events(t *testing.T, topic, id string) []contract.Envelope {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var out []contract.Envelope
	if err := recon.NewKafkaTopics(brokers).Read(ctx, topic, suiteStart, func(r recon.Record) error {
		if r.Key == id {
			e, err := contract.DecodeEnvelope(r.Value)
			if err == nil {
				out = append(out, e)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// oneResult checks the core got exactly one terminal result (P§2.2): one
// distinct event, whatever the relay's redeliveries.
func oneResult(t *testing.T, id, status string) contract.TransferResult {
	t.Helper()
	var res []contract.TransferResult
	seen := map[string]bool{}
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(time.Second) {
		res, seen = nil, map[string]bool{}
		for _, e := range events(t, contract.TopicResults, id) {
			if seen[e.EventID] {
				continue
			}
			seen[e.EventID] = true
			var r contract.TransferResult
			if err := e.DecodePayload(&r); err != nil {
				t.Fatal(err)
			}
			res = append(res, r)
		}
		if len(res) > 0 {
			break
		}
	}
	if len(res) != 1 || string(res[0].Status) != status {
		t.Fatalf("%s: results %+v, want exactly one %s", id, res, status)
	}
	return res[0]
}

func noResult(t *testing.T, id string) {
	t.Helper()
	if es := events(t, contract.TopicResults, id); len(es) != 0 {
		t.Fatalf("%s: %d results to the core, want none", id, len(es))
	}
}

// momKey is money-out-middleware's request-signing key, read from its keys
// volume (money-out-keys-init writes it once; on kind, the Secret behind it);
// no file is written here.
func momKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	b, err := stk.momKey()
	if err != nil {
		t.Fatalf("read the signing key: %v", err)
	}
	key, err := signing.ParsePrivateKey(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// breaker is a (bank middleware, rail)'s breaker from GET /bank-middlewares/health.
func breaker(t *testing.T, bmw, rail string) map[string]any {
	t.Helper()
	_, b := call(t, http.MethodGet, momURL+"/bank-middlewares/health", opsTok, "", nil)
	list, _ := b["bank_middlewares"].([]any)
	for _, e := range list {
		m := e.(map[string]any)
		if m["bank_middleware"] == bmw && m["rail"] == rail {
			return m
		}
	}
	t.Fatalf("no breaker %s/%s in %v", bmw, rail, b)
	return nil
}

// breakerReachesRouting is how long after a breaker change is stored every
// MOM instance routes by it. It takes two loops in a row: the breaker view
// refreshes each second (breakers.RunRefresh), and the route-health
// snapshot, which reads that view, refreshes every MOM_HEALTH_INTERVAL (1s
// in the e2e stacks); the engine v2's health_gate keeps a route down until
// its instance's snapshot says otherwise. 1.5s covered only the first: the
// kind nightly of 2026-12-20 had one MOM still holding A/BIFAST down 1.5s
// after A was forced closed, and its transfer went to C.
const breakerReachesRouting = 2500 * time.Millisecond

func waitBreaker(t *testing.T, state string) map[string]any {
	t.Helper()
	var b map[string]any
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if b = breaker(t, "bank-middleware-a", "BIFAST"); b["state"] == state {
			return b
		}
	}
	t.Fatalf("breaker A/BIFAST is %v, want %s", b["state"], state)
	return b
}

// toC makes A fail before the bank on its first attempt and both same-node
// retries, so the transfer fails over to C (BIFAST's next candidate).
func toC(t *testing.T) {
	t.Helper()
	fault(t, "a", map[string]any{"match": map[string]any{"step": "inquiry"}, "action": "status", "http_status": 503, "times": 3})
}
