//go:build integration

package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/recon"
	"fintech-ledger-playground/internal/moneyout/service"
	"fintech-ledger-playground/internal/moneyout/transfer"
)

// fakeCore is ledger-api's GET /internal/v1/transactions/{id}.
type fakeCore struct {
	mu   sync.Mutex
	txs  map[string]recon.CoreTransaction
	down bool
}

func (f *fakeCore) Transaction(_ context.Context, id string) (recon.CoreTransaction, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return recon.CoreTransaction{}, errors.New("connection refused")
	}
	tx, ok := f.txs[id]
	if !ok {
		return recon.CoreTransaction{}, recon.ErrCoreNotFound
	}
	return tx, nil
}

// outboxTopics reads MOM's outbox as if the relay had published every row
// (the journal), plus records other services publish (the commands).
type outboxTopics struct {
	e     *denv
	extra map[string][]recon.Record
}

func (o *outboxTopics) Read(ctx context.Context, topic string, from time.Time, fn func(recon.Record) error) error {
	rows, err := o.e.store.DB().Query(ctx, `SELECT msg_key, payload::text, created_at FROM outbox WHERE topic = $1 AND created_at >= $2 ORDER BY id`, topic, from)
	if err != nil {
		return err
	}
	var recs []recon.Record
	for rows.Next() {
		var r recon.Record
		var v string
		if err := rows.Scan(&r.Key, &v, &r.Timestamp); err != nil {
			rows.Close()
			return err
		}
		r.Value = []byte(v)
		recs = append(recs, r)
	}
	rows.Close()
	for _, r := range append(recs, o.extra[topic]...) {
		if err := fn(r); err != nil {
			return err
		}
	}
	return nil
}

type renv struct {
	*denv
	core   *fakeCore
	topics *outboxTopics
	acks   *service.CoreAcks
	rec    *service.Reconciler
	today  time.Time
}

func newReconEnv(t *testing.T, o dopts) *renv {
	t.Helper()
	d := newDispatchEnv(t, o)
	e := &renv{denv: d, core: &fakeCore{txs: map[string]recon.CoreTransaction{}}, topics: &outboxTopics{e: d, extra: map[string][]recon.Record{}},
		acks: service.NewCoreAcks(d.store), today: time.Now().In(service.WIB)}
	e.rec = service.NewReconciler(d.store, service.ReconConfig{At: time.Hour, StaleAfter: 24 * time.Hour, AckAfter: time.Hour}).
		WithBanks(d.client, func(string) time.Duration { return 31 * 24 * time.Hour }).WithCore(e.core).WithTopics(e.topics)
	return e
}

// paid makes a transfer from the core (with its own debit), settled by the
// bank as bank says, and acknowledged by the core with the matching entry.
func (e *renv) paid(bank contract.BankResult, want transfer.State) (id, debit string) {
	e.t.Helper()
	e.banks["bmw-a"].answers = []contract.BankResult{bank}
	id, debit = uuid.Must(uuid.NewV7()).String(), uuid.NewString()
	cmd, err := contract.NewEvent(contract.EventTransferRequested, contract.StreamTransfer, id, 1, time.Now(), "4bf92f3577b34da6a3ce929d0e0e4736",
		contract.TransferRequested{Command: contract.CommandDoTransfer, TransferID: id, Amount: contract.Amount{Value: "750965.00", Currency: "IDR"},
			Beneficiary: contract.Beneficiary{BankCode: "022", AccountNo: "0201245681"}, RequestedAt: time.Now().UTC(),
			Metadata: json.RawMessage(`{"core_transaction_id":"` + debit + `"}`)})
	if err != nil {
		e.t.Fatal(err)
	}
	if _, _, err := e.intake.Receive(e.ctx, cmd); err != nil {
		e.t.Fatal(err)
	}
	e.drive(id, want)
	e.core.mu.Lock()
	e.core.txs[debit] = recon.CoreTransaction{ID: debit, Type: "DEBIT", Status: "SETTLED", Amount: 750965, Currency: "IDR", Reference: id}
	entry, coreTx := contract.CoreEntryDebitFinal, debit
	if want == transfer.Failed {
		coreTx = uuid.NewString()
		e.core.txs[debit] = recon.CoreTransaction{ID: debit, Type: "DEBIT", Status: "VOIDED", Amount: 750965, Currency: "IDR", Reference: id}
		e.core.txs[coreTx] = recon.CoreTransaction{ID: coreTx, Type: "VOID", Status: "SETTLED", Amount: 750965, Currency: "IDR", Reference: id,
			OriginalTransactionID: debit}
		entry = contract.CoreEntryVoid
	}
	e.core.mu.Unlock()
	if err := e.acks.Receive(e.ctx, ack(e.t, id, entry, coreTx)); err != nil {
		e.t.Fatal(err)
	}
	return id, debit
}

func (e *renv) run() service.ReconReport {
	e.t.Helper()
	rep, err := e.rec.Run(e.ctx, e.today, "cli")
	if err != nil {
		e.t.Fatalf("recon: %v\n%s", err, e.logs)
	}
	return rep
}

type exRow struct{ typ, mom, ext, bmw string }

func (e *renv) exceptions(id string) []exRow {
	e.t.Helper()
	rows, err := e.store.DB().Query(e.ctx, `SELECT type, mom_value, external_value, coalesce(bank_middleware, '') FROM recon_exceptions
		WHERE transfer_id = $1 ORDER BY id`, id)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []exRow
	for rows.Next() {
		var r exRow
		if err := rows.Scan(&r.typ, &r.mom, &r.ext, &r.bmw); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func (e *renv) state(id string) (transfer.State, int64) {
	e.t.Helper()
	tr, _, err := e.store.GetTransfer(e.ctx, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return tr.State, tr.Version
}

// A day where everything agrees: no exception, every check matched.
func TestReconCleanDay(t *testing.T) {
	e := newReconEnv(t, dopts{})
	ok, _ := e.paid(succeeded, transfer.Succeeded)
	failed, _ := e.paid(invalidAcct, transfer.Failed)
	e.banks["bmw-a"].inquiry = succeeded
	// The bank's inquiry answers per bank, not per transfer: failed's attempt is FAILED at the bank too.
	e.banks["bmw-a"].inquiryFor = map[string]contract.BankResult{failed: invalidAcct}
	rep := e.run()
	if rep.Exceptions != 0 || rep.Transfers != 2 || rep.Matched != 2 || rep.Amount != 2*750965 || rep.Currency != "IDR" {
		t.Fatalf("report = %+v\n%s", rep, e.logs)
	}
	for name, want := range map[string]service.CheckTotals{"bank": {Checked: 2, Matched: 2}, "core": {Checked: 2, Matched: 2},
		"journal": {Checked: 2, Matched: 2}} {
		if rep.Checks[name] != want {
			t.Errorf("check %s = %+v, want %+v", name, rep.Checks[name], want)
		}
	}
	if rep.Checks["statements"].Note != "not_implemented" || len(rep.ByRoute) != 1 || rep.ByRoute[0].BankMiddleware != "bmw-a" ||
		rep.ByRoute[0].Rail != "BIFAST" || rep.ByRoute[0].Transfers != 2 {
		t.Fatalf("report = %+v", rep)
	}
	e.wantEvent("transfer.recon", map[string]any{"outcome": "success", "transfers": 2.0, "matched": 2.0, "exceptions": 0.0, "level": "info"})
	_ = ok
}

// P§5 #16: the bank says SUCCEEDED for a transfer MOM failed, and FAILED for
// one MOM paid. Each is an exception and in the report; nothing is corrected.
func TestReconBankDisagreesBothWays(t *testing.T) {
	for _, c := range []struct {
		name       string
		mom        contract.BankResult
		state      transfer.State
		bank       contract.BankResult
		momS, bnkS string
	}{
		{"MOM FAILED, bank SUCCEEDED", invalidAcct, transfer.Failed, succeeded, "FAILED", "SUCCEEDED"},
		{"MOM SUCCEEDED, bank FAILED", succeeded, transfer.Succeeded, invalidAcct, "SUCCEEDED", "FAILED"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newReconEnv(t, dopts{})
			id, _ := e.paid(c.mom, c.state)
			results := len(e.results(id))
			_, v := e.state(id)
			e.banks["bmw-a"].inquiry = c.bank
			rep := e.run()
			if ex := e.exceptions(id); len(ex) != 1 || ex[0] != (exRow{service.ExBankStatus, c.momS, c.bnkS, "bmw-a"}) {
				t.Fatalf("exceptions = %+v", ex)
			}
			if rep.Mismatched != 1 || rep.Checks["bank"].Mismatched != 1 || rep.ByRoute[0].Mismatched != 1 {
				t.Fatalf("report = %+v", rep)
			}
			st, v2 := e.state(id)
			if st != c.state || v2 != v+1 || len(e.results(id)) != results {
				t.Fatalf("transfer %s v%d → %s v%d, results %d → %d: reconciliation changed a terminal transfer", c.state, v, st, v2,
					results, len(e.results(id)))
			}
			if j := e.journal(id); j[len(j)-1] != contract.EventReconExceptionRaised {
				t.Fatalf("journal = %v", j)
			}
			e.wantEvent("transfer.recon", map[string]any{"outcome": "failure", "reason": service.ExBankStatus, "transfer_id": id,
				"mom_value": c.momS, "external_value": c.bnkS, "parked": false, "level": "error"})
			e.wantEvent("transfer.recon", map[string]any{"outcome": "failure", "reason": "mismatches_found", "mismatched": 1.0, "level": "error"})

			// The report is what GET /reconciliation/{date} serves.
			run, exs, err := e.store.LatestReconRun(e.ctx, e.today)
			if err != nil || run.Status != "ok" || len(exs) != 1 || exs[0].TransferID != id {
				t.Fatalf("stored run %+v %+v %v", run, exs, err)
			}
		})
	}
}

// Re-running a date raises nothing again and changes no transfer.
func TestReconRerunIsIdempotent(t *testing.T) {
	e := newReconEnv(t, dopts{})
	id, _ := e.paid(invalidAcct, transfer.Failed)
	e.banks["bmw-a"].inquiry = succeeded
	first := e.run()
	_, v := e.state(id)
	journal := len(e.journal(id))
	second := e.run()
	if first.NewExceptions != 1 || second.NewExceptions != 0 || second.Exceptions != 1 || second.Mismatched != 1 {
		t.Fatalf("first %+v, second %+v", first, second)
	}
	if _, v2 := e.state(id); v2 != v || len(e.journal(id)) != journal || len(e.exceptions(id)) != 1 {
		t.Fatalf("a re-run changed the transfer: v%d → v%d, journal %d → %d", v, v2, journal, len(e.journal(id)))
	}
	var runs int
	_ = e.store.DB().QueryRow(e.ctx, `SELECT count(*) FROM recon_runs WHERE status = 'ok'`).Scan(&runs)
	if runs != 2 {
		t.Fatalf("runs = %d", runs)
	}
}

// A transfer that isn't final when the bank already is goes to
// NEEDS_MANUAL_REVIEW (review_reason recon), and stays there for ops even
// when a bank event arrives: nothing terminal goes to the core.
func TestReconParksAnOpenTransfer(t *testing.T) {
	e := newReconEnv(t, dopts{timeout: 200 * time.Millisecond})
	e.banks["bmw-a"].delay = time.Second
	e.banks["bmw-a"].inquiry = unknownRes
	id := e.receiveAt("022", "750965.00")
	e.drive(id, transfer.Unknown)
	e.banks["bmw-a"].mu.Lock()
	e.banks["bmw-a"].inquiry = succeeded // the bank paid; MOM hasn't learned it
	e.banks["bmw-a"].mu.Unlock()
	e.run()
	tr, as, _ := e.store.GetTransfer(e.ctx, id)
	if tr.State != transfer.NeedsManualReview || tr.ReviewReason != "recon" || len(e.results(id)) != 0 {
		t.Fatalf("transfer %s (%s), results %d", tr.State, tr.ReviewReason, len(e.results(id)))
	}
	if ex := e.exceptions(id); len(ex) != 1 || ex[0].mom != "UNKNOWN" || ex[0].ext != "SUCCEEDED" {
		t.Fatalf("exceptions = %+v", ex)
	}
	e.wantEvent("transfer.recon", map[string]any{"reason": service.ExBankStatus, "parked": true, "state": "UNKNOWN"})
	if err := e.dispatch.ReceiveBankEvent(e.ctx, bankEvent(t, id, as[0].RequestID, "bmw-a", succeeded)); err != nil {
		t.Fatal(err)
	}
	if tr, _, _ := e.store.GetTransfer(e.ctx, id); tr.State != transfer.NeedsManualReview || len(e.results(id)) != 0 {
		t.Fatalf("after a bank event: %s, results %d", tr.State, len(e.results(id)))
	}
}

// Check 2: a missing ack, a missing core entry, a core entry that isn't the
// outcome's (a voided debit for a paid transfer), and a debit acked for a
// FAILED transfer that wasn't voided.
func TestReconCoreChecks(t *testing.T) {
	e := newReconEnv(t, dopts{})
	e.banks["bmw-a"].inquiry = succeeded
	clean, _ := e.paid(succeeded, transfer.Succeeded)
	voidedPaid, debit := e.paid(succeeded, transfer.Succeeded)
	e.core.txs[debit] = recon.CoreTransaction{ID: debit, Type: "DEBIT", Status: "VOIDED", Amount: 750965, Currency: "IDR", Reference: voidedPaid}
	gone, debit2 := e.paid(succeeded, transfer.Succeeded)
	delete(e.core.txs, debit2)
	wrongAmount, debit3 := e.paid(succeeded, transfer.Succeeded)
	e.core.txs[debit3] = recon.CoreTransaction{ID: debit3, Type: "DEBIT", Status: "SETTLED", Amount: 750966, Currency: "IDR", Reference: wrongAmount}
	e.banks["bmw-a"].answers = []contract.BankResult{succeeded}
	unacked := e.receiveAt("022", "750965.00")
	e.drive(unacked, transfer.Succeeded)

	e.rec = service.NewReconciler(e.store, service.ReconConfig{At: time.Hour, StaleAfter: 24 * time.Hour, AckAfter: 0}).
		WithBanks(e.client, func(string) time.Duration { return 31 * 24 * time.Hour }).WithCore(e.core).WithTopics(e.topics)
	rep := e.run()
	for id, want := range map[string]exRow{
		voidedPaid:  {service.ExCoreMismatch, "DEBIT_FINAL DEBIT SETTLED 750965 IDR ref=" + voidedPaid, "DEBIT VOIDED 750965 IDR ref=" + voidedPaid, ""},
		gone:        {service.ExCoreMissing, "DEBIT_FINAL DEBIT SETTLED 750965 IDR ref=" + gone, "not found", ""},
		wrongAmount: {service.ExCoreMismatch, "DEBIT_FINAL DEBIT SETTLED 750965 IDR ref=" + wrongAmount, "DEBIT SETTLED 750966 IDR ref=" + wrongAmount, ""},
		unacked:     {service.ExCoreAckMissing, "SUCCEEDED core_ack=pending", "no acknowledgement", ""},
	} {
		if ex := e.exceptions(id); len(ex) != 1 || ex[0] != want {
			t.Errorf("%s: exceptions = %+v, want %+v", id, ex, want)
		}
		if st, _ := e.state(id); st != transfer.Succeeded {
			t.Errorf("%s moved to %s", id, st)
		}
	}
	if len(e.exceptions(clean)) != 0 || rep.Checks["core"] != (service.CheckTotals{Checked: 5, Matched: 1, Mismatched: 4}) {
		t.Fatalf("core check %+v, clean exceptions %+v", rep.Checks["core"], e.exceptions(clean))
	}

	// ledger-api down: unverified, not a mismatch.
	e2 := newReconEnv(t, dopts{})
	e2.banks["bmw-a"].inquiry = succeeded
	e2.paid(succeeded, transfer.Succeeded)
	e2.core.down = true
	if rep := e2.run(); rep.Exceptions != 0 || rep.Checks["core"].Unverified != 1 {
		t.Fatalf("ledger-api down: %+v", rep)
	}
}

// Check 2: every valid do_transfer on the commands topic has a transfer; an
// invalid one was refused at intake and is skipped.
func TestReconCommandWithoutTransfer(t *testing.T) {
	e := newReconEnv(t, dopts{})
	e.banks["bmw-a"].inquiry = succeeded
	known, _ := e.paid(succeeded, transfer.Succeeded)
	lost := uuid.NewString()
	rec := func(c contract.Envelope) recon.Record {
		b, _ := json.Marshal(c)
		return recon.Record{Key: c.StreamID, Value: b, Timestamp: time.Now()}
	}
	invalid := command(t, uuid.NewString(), "1e6")
	yesterday := command(t, uuid.NewString(), "100.00")
	yr := rec(yesterday)
	yr.Timestamp = e.today.AddDate(0, 0, 1).Add(time.Hour) // after the business day
	e.topics.extra[contract.TopicCommands] = []recon.Record{rec(command(t, known, "750965.00")), rec(command(t, lost, "2500000.00")), rec(invalid), yr}
	rep := e.run()
	if ex := e.exceptions(lost); len(ex) != 1 || ex[0] != (exRow{service.ExCommandMissing, "no transfer", "do_transfer 2500000.00 IDR", ""}) {
		t.Fatalf("exceptions = %+v", ex)
	}
	if rep.Checks["commands"] != (service.CheckTotals{Checked: 2, Matched: 1, Mismatched: 1, Skipped: 1}) {
		t.Fatalf("commands check = %+v", rep.Checks["commands"])
	}
	if len(e.exceptions(yesterday.StreamID)) != 0 {
		t.Fatal("a command outside the business day was checked")
	}
}

// Check 3: a version missing from the journal, or a journal whose last
// version says another state, is an exception; a terminal transfer stays.
func TestReconJournalMismatch(t *testing.T) {
	e := newReconEnv(t, dopts{})
	e.banks["bmw-a"].inquiry = succeeded
	gap, _ := e.paid(succeeded, transfer.Succeeded)
	if _, err := e.store.DB().Exec(e.ctx, `DELETE FROM outbox WHERE topic = $1 AND msg_key = $2 AND payload->>'stream_version' = '2'`,
		contract.TopicJournal, gap); err != nil {
		t.Fatal(err)
	}
	other, _ := e.paid(succeeded, transfer.Succeeded)
	if _, err := e.store.DB().Exec(e.ctx, `UPDATE outbox SET payload = jsonb_set(payload, '{payload,to_state}', '"FAILED"')
		WHERE topic = $1 AND msg_key = $2 AND (payload->>'stream_version')::int = (SELECT version FROM transfers WHERE transfer_id::text = $2)`,
		contract.TopicJournal, other); err != nil {
		t.Fatal(err)
	}
	stG, vG := e.state(gap)
	rep := e.run()
	if ex := e.exceptions(gap); len(ex) != 1 || ex[0].typ != service.ExJournal || ex[0].ext != "missing v2" ||
		ex[0].mom != "SUCCEEDED v"+itoa(vG) {
		t.Fatalf("gap: %+v", ex)
	}
	if ex := e.exceptions(other); len(ex) != 1 || ex[0].typ != service.ExJournal || !strings.HasPrefix(ex[0].ext, "FAILED v") {
		t.Fatalf("other state: %+v", ex)
	}
	if st, _ := e.state(gap); st != stG || rep.Checks["journal"].Mismatched != 2 {
		t.Fatalf("state %s, journal check %+v", st, rep.Checks["journal"])
	}
}

// Check 4: listed, never parked or changed.
func TestReconListsStaleTransfers(t *testing.T) {
	e := newReconEnv(t, dopts{timeout: 200 * time.Millisecond})
	e.banks["bmw-a"].delay = time.Second
	e.banks["bmw-a"].inquiry = unknownRes
	id := e.receiveAt("022", "750965.00")
	e.drive(id, transfer.Unknown)
	// Received days ago: not one of the day's transfers, only stale.
	if _, err := e.store.DB().Exec(e.ctx, `UPDATE transfers SET created_at = now() - interval '3 days', updated_at = now() - interval '2 days'
		WHERE transfer_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	rep := e.run()
	if ex := e.exceptions(id); len(ex) != 1 || ex[0].typ != service.ExStale || ex[0].mom != "UNKNOWN" {
		t.Fatalf("exceptions = %+v", ex)
	}
	if st, _ := e.state(id); st != transfer.Unknown || rep.Checks["stale"].Mismatched != 1 {
		t.Fatalf("state %s, stale %+v", st, rep.Checks["stale"])
	}
	e.wantEvent("transfer.recon", map[string]any{"reason": service.ExStale, "level": "warn", "parked": false})
	// The run still reports it: a stale transfer is an exception to read.
	e.wantEvent("transfer.recon", map[string]any{"reason": "mismatches_found", "exceptions": 1.0, "mismatched": 0.0, "level": "error"})
}

// Check 1 asks only about attempts that reached a bank: one that provably
// never left (connection refused) has nothing to compare.
func TestReconSkipsAttemptsThatNeverReachedTheBank(t *testing.T) {
	e := newReconEnv(t, dopts{down: []string{"bmw-a"}})
	e.banks["bmw-c"].inquiry = succeeded
	id := e.receiveAt("022", "750965.00")
	e.drive(id, transfer.Succeeded)
	if as := e.attempts(id); len(as) < 2 || as[0].ReachedBank || as[len(as)-1].BankMiddleware != "bmw-c" {
		t.Fatalf("attempts = %+v", as)
	}
	rep := e.run()
	if rep.Checks["bank"] != (service.CheckTotals{Checked: 1, Matched: 1}) {
		t.Fatalf("bank check = %+v", rep.Checks["bank"])
	}
}

// Past a bank middleware's look-back nothing is asked; a middleware that
// doesn't answer leaves the attempt unverified, not mismatched.
func TestReconLookbackAndUnreachableBank(t *testing.T) {
	e := newReconEnv(t, dopts{})
	e.banks["bmw-a"].inquiry = succeeded
	e.paid(succeeded, transfer.Succeeded)
	before := inquiryCount(e.banks["bmw-a"])
	e.rec.WithBanks(e.client, func(string) time.Duration { return 0 })
	if rep := e.run(); rep.Checks["bank"].Skipped != 1 || rep.Checks["bank"].Checked != 0 || inquiryCount(e.banks["bmw-a"]) != before {
		t.Fatalf("past the look-back: %+v, inquiries %d → %d", rep.Checks["bank"], before, inquiryCount(e.banks["bmw-a"]))
	}
	e.servers["bmw-a"].Close()
	e.rec.WithBanks(e.client, func(string) time.Duration { return time.Hour })
	if rep := e.run(); rep.Checks["bank"].Unverified != 1 || rep.Exceptions != 0 {
		t.Fatalf("unreachable: %+v", rep)
	}
}

func TestReconRefusesAConcurrentRunOfTheSameDate(t *testing.T) {
	e := newReconEnv(t, dopts{})
	release, ok, err := e.store.LockRecon(e.ctx, e.today)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	defer release()
	if _, err := e.rec.Run(e.ctx, e.today, "cli"); !errors.Is(err, service.ErrReconBusy) {
		t.Fatalf("err = %v", err)
	}
	e.wantEvent("transfer.recon", map[string]any{"outcome": "denied", "reason": "run_in_progress"})
}

// The leader job runs D−1 once, from MOM_RECON_AT (01:00 WIB) on.
func TestReconRunDue(t *testing.T) {
	e := newReconEnv(t, dopts{})
	day := time.Date(2026, 11, 30, 0, 0, 0, 0, service.WIB)
	runs := func() int {
		var n int
		_ = e.store.DB().QueryRow(e.ctx, `SELECT count(*) FROM recon_runs WHERE business_date = '2026-11-29'`).Scan(&n)
		return n
	}
	for _, c := range []struct {
		at   time.Duration
		want int
	}{{30 * time.Minute, 0}, {61 * time.Minute, 1}, {2 * time.Hour, 1}} {
		at := day.Add(c.at)
		e.rec.WithClock(func() time.Time { return at })
		if err := e.rec.RunDue(e.ctx); err != nil {
			t.Fatal(err)
		}
		if runs() != c.want {
			t.Fatalf("at %s: %d runs of 2026-11-29, want %d", at.Format("15:04"), runs(), c.want)
		}
	}
}

func TestReconTablesAreAppendOnly(t *testing.T) {
	e := newReconEnv(t, dopts{})
	id, _ := e.paid(invalidAcct, transfer.Failed)
	e.banks["bmw-a"].inquiry = succeeded
	e.run()
	for _, sql := range []string{
		`UPDATE recon_exceptions SET mom_value = 'SUCCEEDED' WHERE transfer_id = '` + id + `'`,
		`DELETE FROM recon_exceptions`,
		`UPDATE recon_runs SET status = 'failed'`,
		`DELETE FROM recon_runs`,
		`TRUNCATE recon_exceptions`,
	} {
		if _, err := e.store.DB().Exec(e.ctx, sql); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("%s: err = %v", sql, err)
		}
	}
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }

func inquiryCount(s *scripted) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inquiries
}
