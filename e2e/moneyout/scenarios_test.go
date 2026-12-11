//go:build e2e

package moneyout_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"fintech-ledger-playground/internal/bankmw"
	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/signing"
)

// P§5 #1: the happy path through each of A, B, C and D. A takes BIFAST
// first; B is INTRABANK to its own bank (014); C is BIFAST's next candidate
// once A fails before the bank; D takes an amount above BIFAST's limit
// (SKNBI). Each ends SUCCEEDED with one result to the core.
func TestP5_01_HappyPathThroughEachBank(t *testing.T) {
	clean(t)
	for _, c := range []struct {
		name, amount, bank string
		prep               func()
		last               string // the attempt that succeeded, "<bank>/<rail>"
	}{
		{"A", "1000000.00", "022", nil, "bank-middleware-a/BIFAST"},
		{"B", "1000000.00", "014", nil, "bank-middleware-b/INTRABANK"},
		{"C", "1000000.00", "022", func() { toC(t) }, "bank-middleware-c/BIFAST"},
		{"D", "300000000.00", "008", nil, "bank-middleware-d/SKNBI"},
	} {
		t.Run(c.name, func(t *testing.T) {
			clean(t)
			if c.prep != nil {
				c.prep()
			}
			id, v := send(t, c.amount, c.bank, 40, "SUCCEEDED", "FAILED", "NEEDS_MANUAL_REVIEW")
			last := v.Attempts[len(v.Attempts)-1]
			if v.Transfer.State != "SUCCEEDED" || last.BankMiddleware+"/"+last.Rail != c.last || last.Status != "SUCCEEDED" {
				t.Fatalf("%s: %s, attempts %v (last %s/%s)", c.name, v.Transfer.State, who(v), last.BankMiddleware, last.Rail)
			}
			r := oneResult(t, id, "SUCCEEDED")
			if r.BankMiddleware+"/"+r.Rail != c.last {
				t.Fatalf("result %+v", r)
			}
		})
	}
}

// P§5 #2: the same do_transfer twice (a redelivery: another event id, the
// same transfer_id and payload) → exactly one bank call.
func TestP5_02_DuplicateCommandOneBankCall(t *testing.T) {
	clean(t)
	before := simCalls(t, "a")["transfer"]
	id := uuid.NewString()
	first := command(t, id, "1500000.00", "022")
	again := first
	again.EventID = uuid.NewString()
	produce(t, first, again)
	v := wait(t, id, 30, "SUCCEEDED", "FAILED")
	time.Sleep(2 * time.Second) // anything a second dispatch would do
	if got := simCalls(t, "a")["transfer"] - before; got != 1 || len(v.Attempts) != 1 {
		t.Fatalf("bank A transfer calls %d, attempts %v; want 1", got, who(v))
	}
	oneResult(t, id, "SUCCEEDED")
}

// P§5 #3: the same transfer_id with another amount → a conflict, journaled;
// the transfer keeps the first command, and the second makes no bank call.
func TestP5_03_SameIDOtherAmountConflicts(t *testing.T) {
	clean(t)
	before := simCalls(t, "a")["transfer"]
	id := uuid.NewString()
	produce(t, command(t, id, "1000000.00", "022"))
	wait(t, id, 30, "SUCCEEDED")
	produce(t, command(t, id, "2000000.00", "022"))
	var journal []string
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end) && !slices.Contains(journal, contract.EventTransferRejected); time.Sleep(time.Second) {
		journal = nil
		for _, e := range events(t, contract.TopicJournal, id) {
			journal = append(journal, e.EventType)
		}
	}
	_, v := transferOf(t, id)
	if !slices.Contains(journal, contract.EventTransferRejected) || v.Transfer.Amount.Value != "1000000.00" {
		t.Fatalf("journal %v, amount %s", journal, v.Transfer.Amount.Value)
	}
	if got := simCalls(t, "a")["transfer"] - before; got != 1 {
		t.Fatalf("bank A transfer calls %d, want 1", got)
	}
	oneResult(t, id, "SUCCEEDED")
}

// P§5 #4: A times out, the status inquiry later finds it paid → SUCCEEDED on
// A, and no other bank is ever called.
func TestP5_04_TimeoutThenInquirySucceedsNoOtherBank(t *testing.T) {
	clean(t)
	fault(t, "a", map[string]any{"match": map[string]any{"step": "transfer"}, "action": "timeout", "delay_ms": 10000})
	c, d := simCalls(t, "c")["initiate"], simCalls(t, "d")
	id, v := send(t, "1250000.00", "022", 45, "SUCCEEDED", "FAILED", "NEEDS_MANUAL_REVIEW")
	if v.Transfer.State != "SUCCEEDED" || !slices.Equal(who(v), []string{"a:SUCCEEDED"}) {
		t.Fatalf("%s, attempts %v", v.Transfer.State, who(v))
	}
	if simCalls(t, "c")["initiate"] != c || fmt.Sprint(simCalls(t, "d")) != fmt.Sprint(d) {
		t.Fatal("another bank was called")
	}
	journal := ""
	for _, e := range events(t, contract.TopicJournal, id) {
		journal += e.EventType + " "
	}
	if !strings.Contains(journal, contract.EventAttemptUnknown) {
		t.Fatalf("no UNKNOWN on the way: %s", journal)
	}
	oneResult(t, id, "SUCCEEDED")
}

// P§5 #5: A refuses with RAIL_UNAVAILABLE before reaching the bank → its
// same-node retries, then failover to the next candidate → SUCCEEDED.
func TestP5_05_RailUnavailableFailsOver(t *testing.T) {
	clean(t)
	toC(t)
	id, v := send(t, "1000000.00", "022", 40, "SUCCEEDED", "FAILED")
	if !slices.Equal(who(v), []string{"a:FAILED", "a:FAILED", "a:FAILED", "c:SUCCEEDED"}) || v.Attempts[0].Reason != "RAIL_UNAVAILABLE" ||
		v.Attempts[0].ReachedBank {
		t.Fatalf("attempts %+v", v.Attempts)
	}
	oneResult(t, id, "SUCCEEDED")
}

// P§5 #6: INVALID_ACCOUNT → FAILED, no failover.
func TestP5_06_InvalidAccountFailsWithoutFailover(t *testing.T) {
	clean(t)
	fault(t, "a", map[string]any{"match": map[string]any{"step": "inquiry"}, "action": "status", "code": "4041611"})
	c := simCalls(t, "c")["initiate"]
	id, v := send(t, "1000000.00", "022", 30, "SUCCEEDED", "FAILED")
	if v.Transfer.State != "FAILED" || !slices.Equal(who(v), []string{"a:FAILED"}) || v.Attempts[0].Reason != "INVALID_ACCOUNT" ||
		simCalls(t, "c")["initiate"] != c {
		t.Fatalf("%s, attempts %+v", v.Transfer.State, v.Attempts)
	}
	if r := oneResult(t, id, "FAILED"); r.Reason != contract.ReasonInvalidAccount {
		t.Fatalf("result %+v", r)
	}
}

// P§5 #7: A stays pending → NEEDS_MANUAL_REVIEW at the inquiry deadline
// (MOM_INQUIRY_FOR), nothing terminal to the core.
func TestP5_07_PendingForeverParksForReview(t *testing.T) {
	clean(t)
	fault(t, "a", map[string]any{"match": map[string]any{"step": "transfer"}, "action": "pending_then_success", "polls": -1})
	id, v := send(t, "1000000.00", "022", 60, "NEEDS_MANUAL_REVIEW", "SUCCEEDED", "FAILED")
	if v.Transfer.State != "NEEDS_MANUAL_REVIEW" || v.Transfer.ReviewReason != "inquiry_deadline" {
		t.Fatalf("%s (%s)", v.Transfer.State, v.Transfer.ReviewReason)
	}
	noResult(t, id)
}

// P§5 #8: a bank middleware rejects a tampered body, a replayed request, and
// a request signed with another key, and never calls its bank.
func TestP5_08_BankMiddlewareRejectsBadSignatures(t *testing.T) {
	clean(t)
	key := momKey(t)
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	body := func() ([]byte, string) {
		nonce, _ := signing.NewNonce()
		b, _ := json.Marshal(contract.TransferRequest{RequestID: uuid.NewString(), TransferID: uuid.NewString(), AttemptNo: 1, Rail: "BIFAST",
			Amount: contract.Amount{Value: "1000.00", Currency: "IDR"}, Beneficiary: contract.Beneficiary{BankCode: "022", AccountNo: "0201245681"},
			IssuedAt: time.Now().UTC().Truncate(time.Second), Nonce: nonce})
		return b, nonce
	}
	post := func(k ed25519.PrivateKey, signed, sent []byte, nonce string) (int, map[string]any) {
		var req contract.TransferRequest
		_ = json.Unmarshal(signed, &req)
		h, err := signing.NewSigner("mom-1", k).SignNonce(http.MethodPost, bankmw.PathTransfers, signed, req.IssuedAt, nonce)
		if err != nil {
			t.Fatal(err)
		}
		r, _ := http.NewRequest(http.MethodPost, bmwURL["a"]+bankmw.PathTransfers, bytes.NewReader(sent))
		r.Header = h
		r.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		m := map[string]any{}
		_ = json.NewDecoder(resp.Body).Decode(&m)
		return resp.StatusCode, m
	}
	rejected := func(name string, code int, m map[string]any) {
		t.Helper()
		e, _ := m["error"].(map[string]any)
		if code != http.StatusUnauthorized || e["code"] != "invalid_signature" {
			t.Fatalf("%s: %d %v", name, code, m)
		}
	}
	b, n := body()
	if code, m := post(key, b, b, n); code != http.StatusOK {
		t.Fatalf("a valid request: %d %v", code, m)
	}
	code, m := post(key, b, b, n) // the same request again: its nonce is spent
	rejected("replayed", code, m)
	afterValid := simCalls(t, "a")

	b, n = body()
	code, m = post(key, b, bytes.Replace(b, []byte(`"1000.00"`), []byte(`"9000000.00"`), 1), n) // the body changed after signing
	rejected("tampered", code, m)
	b, n = body()
	code, m = post(other, b, b, n) // a key the middleware doesn't trust, under MOM's kid
	rejected("another key", code, m)
	if fmt.Sprint(simCalls(t, "a")) != fmt.Sprint(afterValid) {
		t.Fatalf("the bank was called for a rejected request: %v → %v", afterValid, simCalls(t, "a"))
	}
}

// P§5 #9 (changed 2026-11-27): C's ACK-2 webhook is dropped. It carries the
// only execution token, so C never executes; its status poll ends the
// attempt FAILED OTHER (retry elsewhere) once the bank reports EXPIRED, and
// MOM fails over.
func TestP5_09_DroppedAck2NeverExecutes(t *testing.T) {
	clean(t)
	toC(t)
	fault(t, "c", map[string]any{"match": map[string]any{"step": "ack-2"}, "action": "drop_webhook"})
	exec0 := simCalls(t, "c")["execute"]
	id, v := send(t, "1000000.00", "022", 60, "SUCCEEDED", "FAILED", "NEEDS_MANUAL_REVIEW")
	var c attempt
	for _, a := range v.Attempts {
		if a.BankMiddleware == "bank-middleware-c" {
			c = a
		}
	}
	if c.Status != "FAILED" || c.Reason != "OTHER" || v.Transfer.State != "SUCCEEDED" || !strings.HasPrefix(who(v)[len(v.Attempts)-1], "d:") {
		t.Fatalf("%s, attempts %+v", v.Transfer.State, v.Attempts)
	}
	if simCalls(t, "c")["execute"] != exec0 {
		t.Fatal("C executed without ACK-2's token")
	}
	oneResult(t, id, "SUCCEEDED")
}

// P§5 #10: bank-middleware-c restarts mid-handshake. Its sessions are gone:
// it never executes, the inquiry ends the attempt when the bank reports
// EXPIRED, and C sees execute at most once (here: never).
func TestP5_10_BankMiddlewareCRestartMidHandshake(t *testing.T) {
	clean(t)
	toC(t)
	fault(t, "c", map[string]any{"match": map[string]any{"step": "ack-1"}, "action": "delay", "delay_ms": 3000})
	exec0 := simCalls(t, "c")["execute"]
	id := uuid.NewString()
	produce(t, command(t, id, "1000000.00", "022"))
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		_, v := transferOf(t, id)
		if n := len(v.Attempts); n > 0 && v.Attempts[n-1].BankMiddleware == "bank-middleware-c" {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("never reached C: %v", who(v))
		}
	}
	compose(t, "restart", "bank-middleware-c")
	v := wait(t, id, 90, "SUCCEEDED", "FAILED", "NEEDS_MANUAL_REVIEW")
	if got := simCalls(t, "c")["execute"] - exec0; got > 1 {
		t.Fatalf("C executed %d times", got)
	}
	if v.Transfer.State == "SUCCEEDED" {
		oneResult(t, id, "SUCCEEDED")
	}
	t.Logf("after the restart: %s, attempts %v, C execute calls %d", v.Transfer.State, who(v), simCalls(t, "c")["execute"]-exec0)
}

// P§5 #11: above BI-FAST's limit (250,000,000) → SKNBI/RTGS, never BIFAST.
func TestP5_11_AboveBIFASTLimitRoutesToSKNBIOrRTGS(t *testing.T) {
	clean(t)
	id, v := send(t, "300000000.00", "022", 40, "SUCCEEDED", "FAILED")
	for _, a := range v.Attempts {
		if a.Rail != "SKNBI" && a.Rail != "RTGS" {
			t.Fatalf("attempt on %s: %+v", a.Rail, v.Attempts)
		}
	}
	var routing struct {
		Decisions []struct {
			Rail, Rule, Reason string
			Kept               bool
		} `json:"decisions"`
	}
	_ = json.Unmarshal(v.Transfer.Routing, &routing)
	droppedBIFAST := false
	for _, d := range routing.Decisions {
		// Routing v1 drops it on the limit; the engine v2 (active) already on
		// the class: high_value's rails are RTGS and SKNBI.
		if d.Rail == "BIFAST" && !d.Kept && (d.Rule == "amount_rail_limits" && d.Reason == "above_rail_max" ||
			routingMode == "active" && d.Rule == "service_class" && d.Reason == "rail_not_in_class") {
			droppedBIFAST = true
		}
	}
	if !droppedBIFAST || v.Transfer.State != "SUCCEEDED" {
		t.Fatalf("%s, routing %s", v.Transfer.State, v.Transfer.Routing)
	}
	oneResult(t, id, "SUCCEEDED")
}

// P§5 #12: two MOM instances consume the same command at once (two consumer
// groups: every command reaches both) → one transfer, one dispatch.
func TestP5_12_TwoInstancesOneDispatch(t *testing.T) {
	clean(t)
	before := simCalls(t, "a")["transfer"]
	id, v := send(t, "1750000.00", "022", 30, "SUCCEEDED", "FAILED")
	time.Sleep(2 * time.Second)
	if got := simCalls(t, "a")["transfer"] - before; got != 1 || len(v.Attempts) != 1 {
		t.Fatalf("bank A transfer calls %d, attempts %v", got, who(v))
	}
	seen := 0
	for _, svc := range []string{"money-out-middleware", "money-out-middleware-2"} {
		for _, l := range strings.Split(compose(t, "logs", "--no-color", svc), "\n") {
			if strings.Contains(l, `"event":"transfer.receive"`) && strings.Contains(l, id) {
				seen++
				break
			}
		}
	}
	if seen != 2 {
		t.Fatalf("the command reached %d instances, want 2", seen)
	}
	oneResult(t, id, "SUCCEEDED")
}

// P§5 #13: through the core's payout-adapter, each transfer gets exactly one
// terminal result, and its debit is finalized (SUCCEEDED: no entry, H1) or
// voided (FAILED). payout_clearing holds exactly the paid-out amounts.
func TestP5_13_CoreGetsOneResultAndFinalizesOrReleases(t *testing.T) {
	clean(t)
	user := psql(t, "auth", "INSERT INTO users (email, password_hash) VALUES ('e2e-"+uuid.NewString()[:8]+"@x.io', 'x') RETURNING id")
	user = strings.Split(user, "\n")[0]
	_, b := call(t, http.MethodPost, ledgerURL+"/internal/v1/accounts", onbTok, "open-"+user, map[string]any{"user_id": user})
	acct := b["account"].(map[string]any)["id"].(string)
	if code, b := call(t, http.MethodPost, ledgerURL+"/internal/v1/accounts/"+acct+"/credits", payTok, "credit-"+user,
		map[string]any{"amount": 10_000_000, "currency": "IDR"}); code != http.StatusCreated {
		t.Fatalf("credit: %d %v", code, b)
	}
	clearing := func() int64 {
		n, _ := strconv.ParseInt(psql(t, "auth", `SELECT coalesce(sum(j.amount), 0) FROM ledger.journal_entries j JOIN ledger.ledgers l ON l.id = j.ledger_id
			WHERE l.kind = 'SYSTEM' AND l.code = 'payout_clearing'`), 10, 64)
		return n
	}
	clearing0 := clearing()
	payout := func(amount int64, bank string) string {
		id := uuid.NewString()
		code, b := call(t, http.MethodPost, payoutURL+"/internal/v1/payouts", payTok, "", map[string]any{"transfer_id": id, "account_id": acct,
			"amount": amount, "currency": "IDR", "beneficiary": map[string]any{"bank_code": bank, "account_no": "0201245681"}})
		if code != http.StatusCreated {
			t.Fatalf("payout: %d %v", code, b)
		}
		return id
	}
	paid1, paid2 := payout(1_000_000, "022"), payout(2_000_000, "014")
	for _, id := range []string{paid1, paid2} {
		wait(t, id, 40, "SUCCEEDED")
	}
	fault(t, "a", map[string]any{"match": map[string]any{"step": "inquiry"}, "action": "status", "code": "4041611"})
	failed := payout(1_500_000, "022")
	wait(t, failed, 40, "FAILED")
	for id, want := range map[string]string{paid1: "DEBIT_FINAL", paid2: "DEBIT_FINAL", failed: "VOID"} {
		var v view
		for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(250 * time.Millisecond) {
			if _, v = transferOf(t, id); v.Transfer.CoreAck == "done" {
				break
			}
		}
		status := map[string]string{"DEBIT_FINAL": "SUCCEEDED", "VOID": "FAILED"}[want]
		oneResult(t, id, status)
		if v.Transfer.CoreAck != "done" || v.Transfer.CoreAckEntry != want {
			t.Fatalf("%s: core_ack %s %s, want done %s", id, v.Transfer.CoreAck, v.Transfer.CoreAckEntry, want)
		}
		entries := psql(t, "auth", "SELECT string_agg(type || ':' || status, ',' ORDER BY created_at) FROM ledger.transactions WHERE reference = '"+id+"'")
		wantEntries := map[string]string{"DEBIT_FINAL": "DEBIT:SETTLED", "VOID": "DEBIT:VOIDED,VOID:SETTLED"}[want]
		if entries != wantEntries {
			t.Fatalf("%s: core entries %s, want %s", id, entries, wantEntries)
		}
	}
	if got := clearing() - clearing0; got != 3_000_000 {
		t.Fatalf("payout_clearing moved by %d, want the paid-out 3,000,000", got)
	}
	if bal := psql(t, "auth", "SELECT balance FROM ledger.ledgers WHERE account_id = '"+acct+"'"); bal != "7000000" {
		t.Fatalf("balance %s, want 7000000", bal)
	}
}

// P§5 #14: MOM crashes after committing a state change but before
// publishing it (Kafka down, then MOM killed). On restart the relay publishes
// it: every journal version once from the consumer's view, no gap, one result.
func TestP5_14_OutboxPublishesOnceAfterACrash(t *testing.T) {
	clean(t)
	fault(t, "a", map[string]any{"match": map[string]any{"step": "transfer"}, "action": "delay", "delay_ms": 6000})
	id := uuid.NewString()
	produce(t, command(t, id, "1000000.00", "022"))
	wait(t, id, 30, "DISPATCHING")
	compose(t, "stop", "kafka")
	t.Cleanup(func() { // whatever happened: Kafka and both instances back, and consuming, for the next scenario
		_ = exec.Command("docker", "compose", "up", "-d", "--wait", "--no-deps", "kafka").Run()
		_ = exec.Command("docker", "compose", "up", "-d", "--wait", "--no-deps", "money-out-middleware", "money-out-middleware-2").Run()
		waitConsuming(t)
	})
	for end := time.Now().Add(60 * time.Second); psql(t, "money_out", "SELECT state FROM transfers WHERE transfer_id = '"+id+"'") != "SUCCEEDED"; time.Sleep(500 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the transfer didn't commit SUCCEEDED while Kafka was down")
		}
	}
	unpublished := psql(t, "money_out", "SELECT count(*) FROM outbox WHERE msg_key = '"+id+"' AND published_at IS NULL")
	if unpublished == "0" {
		t.Fatal("everything was published before the crash: the scenario didn't happen")
	}
	compose(t, "kill", "-s", "SIGKILL", "money-out-middleware", "money-out-middleware-2")
	compose(t, "up", "-d", "--wait", "--no-deps", "kafka")
	compose(t, "up", "-d", "--wait", "--no-deps", "money-out-middleware", "money-out-middleware-2")
	for end := time.Now().Add(60 * time.Second); psql(t, "money_out", "SELECT count(*) FROM outbox WHERE msg_key = '"+id+"' AND published_at IS NULL") != "0"; time.Sleep(time.Second) {
		if time.Now().After(end) {
			t.Fatal("the relay didn't publish after the restart")
		}
	}
	version, _ := strconv.ParseInt(psql(t, "money_out", "SELECT version FROM transfers WHERE transfer_id = '"+id+"'"), 10, 64)
	byVersion := map[int64]map[string]bool{}
	for _, e := range events(t, contract.TopicJournal, id) {
		if byVersion[e.StreamVersion] == nil {
			byVersion[e.StreamVersion] = map[string]bool{}
		}
		byVersion[e.StreamVersion][e.EventID] = true
	}
	for v := int64(1); v <= version; v++ {
		if len(byVersion[v]) != 1 {
			t.Fatalf("journal version %d: %d distinct events (%s unpublished before the crash)", v, len(byVersion[v]), unpublished)
		}
	}
	if len(byVersion) != int(version) {
		t.Fatalf("journal has versions %v, the row %d", byVersion, version)
	}
	oneResult(t, id, "SUCCEEDED")
}

// P§5 #15: A fails repeatedly → its breaker opens → new transfers route to
// the next candidate; an in-flight UNKNOWN on A still resolves by inquiry
// against A; after the cool-down a probe succeeds and the breaker closes.
func TestP5_15_CircuitBreaker(t *testing.T) {
	clean(t)
	// X: A times out (UNKNOWN, counts 1), and A's status stays unanswered for now.
	fault(t, "a", map[string]any{"match": map[string]any{"step": "transfer"}, "action": "timeout", "delay_ms": 10000})
	fault(t, "a", map[string]any{"match": map[string]any{"step": "status"}, "action": "status", "http_status": 500, "times": 1000})
	x, v := send(t, "1000000.00", "022", 30, "UNKNOWN")
	if !slices.Equal(who(v), []string{"a:UNKNOWN"}) {
		t.Fatalf("X attempts %v", who(v))
	}
	// Y: three more failures before the bank → 4 → OPEN; Y fails over to C.
	toC(t)
	_, v = send(t, "1000000.00", "022", 40, "SUCCEEDED", "FAILED")
	b := waitBreaker(t, "OPEN")
	if v.Transfer.State != "SUCCEEDED" || !strings.HasPrefix(who(v)[len(v.Attempts)-1], "c:") || b["opened_at"] == nil {
		t.Fatalf("Y %s %v, breaker %v", v.Transfer.State, who(v), b)
	}
	// Z while A is OPEN: straight to C; A is never called.
	before := simCalls(t, "a")["transfer"]
	_, v = send(t, "1000000.00", "022", 30, "SUCCEEDED", "FAILED")
	if !strings.HasPrefix(who(v)[0], "c:") || simCalls(t, "a")["transfer"] != before {
		t.Fatalf("Z attempts %v, A transfer calls +%d", who(v), simCalls(t, "a")["transfer"]-before)
	}
	// X's inquiry still goes to A, open or not: once A answers, X is SUCCEEDED on A.
	for _, u := range []string{simURL["a"]} {
		req, _ := http.NewRequest(http.MethodDelete, u+"/_sim/faults", nil)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}
	v = wait(t, x, 30, "SUCCEEDED", "FAILED")
	if !slices.Equal(who(v), []string{"a:SUCCEEDED"}) {
		t.Fatalf("X attempts %v", who(v))
	}
	// After the cool-down (5s) a probe goes to A, succeeds, and the breaker closes.
	time.Sleep(5500 * time.Millisecond)
	_, v = send(t, "1000000.00", "022", 30, "SUCCEEDED", "FAILED")
	if !slices.Equal(who(v), []string{"a:SUCCEEDED"}) {
		t.Fatalf("probe attempts %v", who(v))
	}
	waitBreaker(t, "CLOSED")
	breakerEvents := 0
	for _, e := range events(t, contract.TopicJournal, "bank-middleware-a/BIFAST") {
		if e.EventType == contract.EventBreakerChanged {
			breakerEvents++
		}
	}
	if breakerEvents < 3 { // CLOSED → OPEN → HALF_OPEN → CLOSED
		t.Fatalf("BreakerChanged events %d, want at least 3", breakerEvents)
	}
}

// P§5 #16: the simulator reports SUCCEEDED for a transfer MOM recorded as
// FAILED, and FAILED for one MOM paid → the reconciliation raises an
// exception for each, the report shows them, and nothing is corrected.
func TestP5_16_ReconciliationFlagsBothDirections(t *testing.T) {
	clean(t)
	paidA, _ := send(t, "1100000.00", "022", 30, "SUCCEEDED")
	paidB, _ := send(t, "1200000.00", "014", 30, "SUCCEEDED")
	// MOM SUCCEEDED, bank FAILED: simulator A forgets its transfers, so its
	// status inquiry answers "not found", which bank-middleware-a maps to FAILED.
	if code, _ := call(t, http.MethodPost, simURL["a"]+"/_sim/reset", "", "", nil); code >= 300 {
		t.Fatalf("reset: %d", code)
	}
	// MOM FAILED, bank SUCCEEDED: MOM never records that by itself, so the
	// test edits B's attempt in MOM's database (simulator B has it as paid).
	psql(t, "money_out", "UPDATE attempts SET status = 'FAILED', reason = 'OTHER' WHERE transfer_id = '"+paidB+"'")
	_, va := transferOf(t, paidA)
	_, vb := transferOf(t, paidB)
	time.Sleep(3 * time.Second) // past MOM_RECON_JOURNAL_SETTLE
	day := time.Now().In(time.FixedZone("WIB", 7*3600)).Format(time.DateOnly)
	out, err := exec.Command("docker", "compose", "run", "--rm", "--no-deps", "-T", "money-out-middleware", "recon", "--date", day).Output()
	if err != nil {
		t.Fatalf("recon: %v\n%s", err, out)
	}
	var rep map[string]any
	if err := json.Unmarshal(out[bytes.Index(out, []byte("{\n")):], &rep); err != nil {
		t.Fatalf("report: %v\n%s", err, out)
	}
	_, body := call(t, http.MethodGet, momURL+"/reconciliation/"+day, opsTok, "", nil)
	found := map[string]map[string]any{}
	for _, e := range body["exceptions"].([]any) {
		m := e.(map[string]any)
		if m["type"] == "bank_status_mismatch" {
			found[m["transfer_id"].(string)] = m
		}
	}
	if e := found[paidA]; e == nil || e["mom_value"] != "SUCCEEDED" || e["external_value"] != "FAILED" {
		t.Fatalf("A: %v", e)
	}
	if e := found[paidB]; e == nil || e["mom_value"] != "FAILED" || e["external_value"] != "SUCCEEDED" {
		t.Fatalf("B: %v", e)
	}
	if rep["mismatched"].(float64) < 2 {
		t.Fatalf("report %v", rep)
	}
	for id, before := range map[string]view{paidA: va, paidB: vb} {
		_, after := transferOf(t, id)
		if after.Transfer.State != before.Transfer.State || after.Transfer.State != "SUCCEEDED" {
			t.Fatalf("%s: %s → %s, reconciliation changed a terminal transfer", id, before.Transfer.State, after.Transfer.State)
		}
		oneResult(t, id, "SUCCEEDED")
	}
}

// RUNBOOK, "force a circuit breaker": an operator opens A's breaker with the
// CLI, new transfers go to the next candidate, and closing it brings A back.
func TestRunbook_ForceBreaker(t *testing.T) {
	clean(t)
	force := func(state string) {
		t.Helper()
		out, err := exec.Command("docker", "compose", "run", "--rm", "--no-deps", "-T", "money-out-middleware", "breaker",
			"--bank-middleware", "bank-middleware-a", "--rail", "BIFAST", "--state", state, "--by", "e2e-operator").CombinedOutput()
		if err != nil || !strings.Contains(string(out), "bank-middleware-a/BIFAST "+state+" (changed: true)") {
			t.Fatalf("force %s: %v\n%s", state, err, out)
		}
	}
	force("OPEN")
	waitBreaker(t, "OPEN")
	time.Sleep(1500 * time.Millisecond) // every instance's breaker view refreshes each second
	_, v := send(t, "1000000.00", "022", 30, "SUCCEEDED", "FAILED")
	if !strings.HasPrefix(who(v)[0], "c:") {
		t.Fatalf("with A forced open: %v", who(v))
	}
	force("CLOSED")
	waitBreaker(t, "CLOSED")
	time.Sleep(1500 * time.Millisecond) // every instance's breaker view refreshes each second
	_, v = send(t, "1000000.00", "022", 30, "SUCCEEDED", "FAILED")
	if !slices.Equal(who(v), []string{"a:SUCCEEDED"}) {
		t.Fatalf("with A forced closed: %v", who(v))
	}
	forced := 0
	for _, e := range events(t, contract.TopicJournal, "bank-middleware-a/BIFAST") {
		var p struct{ Actor, Reason string }
		if e.EventType == contract.EventBreakerChanged && json.Unmarshal(e.Payload, &p) == nil && p.Actor == "e2e-operator" && p.Reason == "forced" {
			forced++
		}
	}
	if forced != 2 {
		t.Fatalf("forced BreakerChanged events = %d, want 2", forced)
	}
}

// RUNBOOK, "handle NEEDS_MANUAL_REVIEW": a transfer parked at the inquiry
// deadline is resolved with the CLI once the bank's answer is known; it
// finishes with one result, and a second resolution is refused.
func TestRunbook_ResolveParkedTransfer(t *testing.T) {
	clean(t)
	fault(t, "a", map[string]any{"match": map[string]any{"step": "transfer"}, "action": "pending_then_success", "polls": -1})
	id, v := send(t, "1000000.00", "022", 60, "NEEDS_MANUAL_REVIEW", "SUCCEEDED", "FAILED")
	if v.Transfer.State != "NEEDS_MANUAL_REVIEW" {
		t.Fatalf("not parked: %s", v.Transfer.State)
	}
	resolve := func() (string, error) {
		out, err := exec.Command("docker", "compose", "run", "--rm", "--no-deps", "-T", "money-out-middleware", "resolve",
			"--transfer", id, "--status", "SUCCEEDED", "--bank-reference", "OPS-CHECKED-1", "--by", "e2e-operator").CombinedOutput()
		return string(out), err
	}
	if out, err := resolve(); err != nil || !strings.Contains(out, id+" SUCCEEDED") {
		t.Fatalf("resolve: %v\n%s", err, out)
	}
	r := oneResult(t, id, "SUCCEEDED")
	if r.BankReference == "" || r.BankMiddleware != "bank-middleware-a" {
		t.Fatalf("result %+v", r)
	}
	var journal []string
	for _, e := range events(t, contract.TopicJournal, id) {
		journal = append(journal, e.EventType)
	}
	if !slices.Contains(journal, contract.EventTransferResolved) {
		t.Fatalf("journal %v", journal)
	}
	if out, err := resolve(); err == nil {
		t.Fatalf("a second resolution was accepted:\n%s", out)
	}
}
