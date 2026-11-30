//go:build integration

package payout_test

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/payout"
	"fintech-ledger-playground/internal/service"
)

// requested makes a debited payout of amount from a fresh account holding balance.
func (e *env) requested(balance, amount int64) (payout.Payout, string) {
	e.t.Helper()
	acct := e.account(balance)
	p, _, err := e.svc.Request(e.ctx, e.request(acct, amount))
	if err != nil || p.Stage != payout.StageRequested {
		e.t.Fatalf("payout: %+v %v", p, err)
	}
	return p, acct
}

// result is MOM's terminal result for a transfer (T§3.3).
func result(t *testing.T, transferID string, status contract.Status) contract.Envelope {
	t.Helper()
	typ, reason := contract.EventTransferSucceeded, contract.Reason("")
	if status == contract.StatusFailed {
		typ, reason = contract.EventTransferFailed, contract.ReasonInvalidAccount
	}
	ev, err := contract.NewEvent(typ, contract.StreamTransfer, transferID, 5, time.Now(), traceHex, contract.TransferResult{
		TransferID: transferID, Status: status, Reason: reason, BankMiddleware: "bank-middleware-a", Rail: "BIFAST",
		BankReference: "REF-1", Attempts: 1, CompletedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

type ackRow struct {
	eventID string
	ack     contract.TransferAcknowledged
}

func (e *env) acks(transferID string) []ackRow {
	e.t.Helper()
	rows, err := e.pool.Query(e.ctx, `SELECT payload::text FROM payout.outbox WHERE msg_key = $1 AND topic = $2 ORDER BY id`,
		transferID, contract.TopicCoreAcks)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []ackRow
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			e.t.Fatal(err)
		}
		env, err := contract.DecodeEnvelope([]byte(payload))
		var a contract.TransferAcknowledged
		if err == nil {
			err = env.DecodePayload(&a)
		}
		if err != nil || env.EventType != contract.EventTransferAcknowledged || env.StreamID != transferID {
			e.t.Fatalf("ack row %s (%v)", payload, err)
		}
		out = append(out, ackRow{env.EventID, a})
	}
	return out
}

func (e *env) apply(ev contract.Envelope) {
	e.t.Helper()
	if err := e.svc.ApplyResult(e.ctx, ev); err != nil {
		e.t.Fatalf("apply %s: %v", ev.EventType, err)
	}
}

func (e *env) get(id string) payout.Payout {
	e.t.Helper()
	p, err := e.svc.Get(e.ctx, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

// T§2.3, H1: SUCCEEDED makes no core entry (the debit was the final debit),
// and the ack names the debit.
func TestSucceededResultFinalizesWithoutACoreEntry(t *testing.T) {
	e := newEnv(t)
	p, acct := e.requested(5_000_000, 2_500_000)
	ev := result(t, p.TransferID, contract.StatusSucceeded)
	e.apply(ev)
	got := e.get(p.TransferID)
	if got.Stage != payout.StageSucceeded || got.ResultEventID != ev.EventID || got.ResultStatus != "SUCCEEDED" || got.VoidTransactionID != "" {
		t.Fatalf("payout = %+v", got)
	}
	if n := e.int(`SELECT count(*) FROM ledger.transactions WHERE reference = $1`, p.TransferID); n != 1 || e.voids.Load() != 0 ||
		e.balance(acct) != 2_500_000 || e.clearing() != 2_500_000 {
		t.Fatalf("core transactions %d, voids %d, balance %d, clearing %d", n, e.voids.Load(), e.balance(acct), e.clearing())
	}
	acks := e.acks(p.TransferID)
	if len(acks) != 1 || acks[0].ack != (contract.TransferAcknowledged{TransferID: p.TransferID, ResultEventID: ev.EventID,
		CoreEntry: contract.CoreEntryDebitFinal, CoreTransactionID: p.DebitTransactionID}) {
		t.Fatalf("acks = %+v", acks)
	}
	e.wantEvent("payout.result_applied", map[string]any{"outcome": "success", "core_entry": "DEBIT_FINAL", "duplicate": false,
		"core_transaction_id": p.DebitTransactionID, "level": "info"})
}

// T§2.3: FAILED voids the debit with payout-release:<transfer_id>; the
// money is back, payout_clearing is back, and the ack names the void.
func TestFailedResultVoidsTheDebit(t *testing.T) {
	e := newEnv(t)
	p, acct := e.requested(5_000_000, 2_500_000)
	ev := result(t, p.TransferID, contract.StatusFailed)
	e.apply(ev)
	got := e.get(p.TransferID)
	if got.Stage != payout.StageReleased || got.VoidTransactionID == "" || got.ResultStatus != "FAILED" {
		t.Fatalf("payout = %+v", got)
	}
	var typ, status, orig, ref, origStatus string
	if err := e.pool.QueryRow(e.ctx, `SELECT v.type, v.status, v.original_transaction_id, v.reference, d.status
		FROM ledger.transactions v JOIN ledger.transactions d ON d.id = v.original_transaction_id WHERE v.id = $1`, got.VoidTransactionID).
		Scan(&typ, &status, &orig, &ref, &origStatus); err != nil {
		t.Fatal(err)
	}
	if typ != "VOID" || status != "SETTLED" || orig != p.DebitTransactionID || ref != p.TransferID || origStatus != "VOIDED" {
		t.Fatalf("core void: %s %s orig=%s ref=%s debit=%s", typ, status, orig, ref, origStatus)
	}
	if e.balance(acct) != 5_000_000 || e.clearing() != 0 {
		t.Fatalf("balance %d, clearing %d", e.balance(acct), e.clearing())
	}
	acks := e.acks(p.TransferID)
	if len(acks) != 1 || acks[0].ack != (contract.TransferAcknowledged{TransferID: p.TransferID, ResultEventID: ev.EventID,
		CoreEntry: contract.CoreEntryVoid, CoreTransactionID: got.VoidTransactionID}) {
		t.Fatalf("acks = %+v", acks)
	}
	e.wantEvent("payout.result_applied", map[string]any{"outcome": "success", "core_entry": "VOID", "level": "info"})
}

// Review Focus 3: a FAILED result redelivered (Kafka redelivery, or a restart
// before the offset commit) voids once; the void key replays, and the ack is
// the same event, which MOM deduplicates.
func TestRedeliveredFailedResultVoidsOnce(t *testing.T) {
	t.Run("after it was applied", func(t *testing.T) {
		e := newEnv(t)
		p, acct := e.requested(5_000_000, 1_000_000)
		ev := result(t, p.TransferID, contract.StatusFailed)
		e.apply(ev)
		first := e.acks(p.TransferID)
		e.apply(ev)
		e.apply(ev)
		if e.voids.Load() != 1 || e.balance(acct) != 5_000_000 {
			t.Fatalf("void calls %d, balance %d", e.voids.Load(), e.balance(acct))
		}
		if acks := e.acks(p.TransferID); len(acks) != 1 || acks[0] != first[0] {
			t.Fatalf("acks = %+v, want the first one only", acks)
		}
		e.wantEvent("payout.result_applied", map[string]any{"outcome": "success", "duplicate": true, "stage": "RELEASED"})

		// After the outbox purge (OUTBOX_RETENTION) the ack is gone; a
		// redelivery (a group reset: results stay 7 days) writes the same one.
		if _, err := e.pool.Exec(e.ctx, `DELETE FROM payout.outbox WHERE topic = $1 AND msg_key = $2`, contract.TopicCoreAcks, p.TransferID); err != nil {
			t.Fatal(err)
		}
		e.apply(ev)
		if acks := e.acks(p.TransferID); len(acks) != 1 || acks[0] != first[0] || e.voids.Load() != 1 {
			t.Fatalf("after the purge: acks %+v, voids %d", acks, e.voids.Load())
		}
	})
	for _, f := range []fault{faultLost503, faultLostConn, faultPending, faultUnreachable} {
		t.Run(string(f), func(t *testing.T) {
			e := newEnv(t)
			p, acct := e.requested(5_000_000, 1_000_000)
			ev := result(t, p.TransferID, contract.StatusFailed)
			e.inject(f)
			if f == faultLostConn || f == faultUnreachable {
				e.inject(f) // net/http resends a keyed request once on a reused connection
			}
			e.apply(ev) // the void's answer is lost or undecided
			if got := e.get(p.TransferID); got.Stage != payout.StageReleasing || len(e.acks(p.TransferID)) != 0 {
				t.Fatalf("after the lost void: %+v, acks %d", got, len(e.acks(p.TransferID)))
			}
			e.apply(ev) // redelivered
			got := e.get(p.TransferID)
			if got.Stage != payout.StageReleased {
				t.Fatalf("after redelivery: %+v", got)
			}
			if n := e.int(`SELECT count(*) FROM ledger.transactions WHERE type = 'VOID' AND original_transaction_id = $1`, p.DebitTransactionID); n != 1 {
				t.Fatalf("core voids = %d, want 1", n)
			}
			if acks := e.acks(p.TransferID); len(acks) != 1 || acks[0].ack.CoreTransactionID != got.VoidTransactionID ||
				e.balance(acct) != 5_000_000 || e.clearing() != 0 {
				t.Fatalf("acks %+v, balance %d, clearing %d", acks, e.balance(acct), e.clearing())
			}
		})
	}
	t.Run("not redelivered: the release job finishes it", func(t *testing.T) {
		e := newEnv(t)
		p, acct := e.requested(5_000_000, 1_000_000)
		e.inject(faultLost503)
		e.apply(result(t, p.TransferID, contract.StatusFailed))
		e.wantEvent("payout.result_applied", map[string]any{"outcome": "failure", "reason": "ledger_unavailable", "stage": "RELEASING", "level": "warn"})
		time.Sleep(20 * time.Millisecond)
		if err := e.svc.ResumeReleases(e.ctx); err != nil {
			t.Fatal(err)
		}
		if got := e.get(p.TransferID); got.Stage != payout.StageReleased || len(e.acks(p.TransferID)) != 1 || e.balance(acct) != 5_000_000 {
			t.Fatalf("after the release job: %+v", got)
		}
	})
}

// MOM sends exactly one result per transfer. A second one that disagrees is
// a bug to alert on, never something to act on: no void for a paid transfer.
func TestConflictingResultChangesNothing(t *testing.T) {
	e := newEnv(t)
	paid, acct := e.requested(5_000_000, 1_000_000)
	e.apply(result(t, paid.TransferID, contract.StatusSucceeded))
	e.apply(result(t, paid.TransferID, contract.StatusFailed))
	if got := e.get(paid.TransferID); got.Stage != payout.StageSucceeded || e.voids.Load() != 0 || e.balance(acct) != 4_000_000 ||
		len(e.acks(paid.TransferID)) != 1 {
		t.Fatalf("paid transfer after a FAILED: %+v, voids %d", got, e.voids.Load())
	}
	e.wantEvent("payout.result_applied", map[string]any{"outcome": "failure", "reason": "conflicting_result", "level": "error"})

	released, _ := e.requested(5_000_000, 1_000_000)
	e.apply(result(t, released.TransferID, contract.StatusFailed))
	e.apply(result(t, released.TransferID, contract.StatusSucceeded))
	if got := e.get(released.TransferID); got.Stage != payout.StageReleased || len(e.acks(released.TransferID)) != 1 {
		t.Fatalf("released transfer after a SUCCEEDED: %+v", got)
	}
}

func TestResultRefusals(t *testing.T) {
	e := newEnv(t)
	refused := e.request(e.account(10), 1_000) // insufficient funds: no command, so no result should come
	if p, _, _ := e.svc.Request(e.ctx, refused); p.Stage != payout.StageRefused {
		t.Fatalf("setup: %+v", p)
	}
	p, _ := e.requested(5_000_000, 1_000)
	wrongType := result(t, p.TransferID, contract.StatusSucceeded)
	wrongType.EventType = contract.EventTransferFailed
	unknownField := result(t, p.TransferID, contract.StatusSucceeded)
	unknownField.Payload = json.RawMessage(`{"transfer_id":"` + p.TransferID + `","status":"SUCCEEDED","attempts":1,"completed_at":"2026-11-29T00:00:00Z","rail_hint":"x"}`)
	notTerminal := result(t, p.TransferID, contract.StatusSucceeded)
	notTerminal.Payload = json.RawMessage(`{"transfer_id":"` + p.TransferID + `","status":"PROCESSING","attempts":1,"completed_at":"2026-11-29T00:00:00Z"}`)
	badID := result(t, p.TransferID, contract.StatusSucceeded)
	badID.EventID = "nope"
	command, _ := contract.NewEvent(contract.EventTransferRequested, contract.StreamTransfer, p.TransferID, 1, time.Now(), "", map[string]string{})
	for _, c := range []struct {
		name   string
		ev     contract.Envelope
		reason string
		level  string
	}{
		{"unknown transfer", result(t, uuid.NewString(), contract.StatusSucceeded), "unknown_transfer", "warn"},
		{"event type and status disagree", wrongType, "invalid_input", "warn"},
		{"unknown field", unknownField, "invalid_input", "warn"},
		{"not a terminal status", notTerminal, "invalid_input", "warn"},
		{"event id not a UUID", badID, "invalid_input", "warn"},
		{"not a result", command, "invalid_input", "warn"},
		{"a result for a refused payout", result(t, refused.TransferID, contract.StatusFailed), "unexpected_stage", "error"},
	} {
		e.logs.Reset()
		e.apply(c.ev)
		e.wantEvent("payout.result_applied", map[string]any{"reason": c.reason, "level": c.level})
	}
	if got := e.get(p.TransferID); got.Stage != payout.StageRequested || e.voids.Load() != 0 {
		t.Fatalf("payout changed: %+v", got)
	}
}

// The core refuses the void (ops voided the debit by hand, with another
// key): the payout stays RELEASING, alerting, and no ack claims a void the
// adapter didn't make.
func TestRefusedVoidStaysReleasing(t *testing.T) {
	e := newEnv(t)
	p, _ := e.requested(5_000_000, 1_000_000)
	if r, err := e.ledger.Void(e.ctx, service.VoidCommand{Request: coreReq("ops", "manual-"+p.TransferID), TransactionID: p.DebitTransactionID,
		Reason: "manual"}); err != nil || r.Status != 201 {
		t.Fatalf("manual void: %d %s %v", r.Status, r.Body, err)
	}
	e.apply(result(t, p.TransferID, contract.StatusFailed))
	got := e.get(p.TransferID)
	if got.Stage != payout.StageReleasing || got.ReleaseAttempts != 1 || len(e.acks(p.TransferID)) != 0 {
		t.Fatalf("payout = %+v, acks %d", got, len(e.acks(p.TransferID)))
	}
	e.wantEvent("payout.result_applied", map[string]any{"outcome": "failure", "reason": "void_refused", "refusal_code": "not_voidable",
		"level": "error", "stage": "RELEASING"})
}

// P§5 #13: each transfer gets one terminal result, and its debit is
// finalized or voided accordingly. After a mix settles, payout_clearing
// holds exactly the paid-out amounts (H1: SUCCEEDED makes no entry), every
// failed payout's money is back, and each transfer has one ack.
func TestClearingAfterAMixOfResults(t *testing.T) {
	e := newEnv(t)
	acct := e.account(100_000_000)
	var paid int64
	type one struct {
		p      payout.Payout
		status contract.Status
	}
	var all []one
	for i := range 8 {
		amount := int64(1_000_000 * (i + 1))
		p, _, err := e.svc.Request(e.ctx, e.request(acct, amount))
		if err != nil || p.Stage != payout.StageRequested {
			t.Fatalf("payout %d: %+v %v", i, p, err)
		}
		status := contract.StatusFailed
		if i%3 == 0 {
			status, paid = contract.StatusSucceeded, paid+amount
		}
		all = append(all, one{p, status})
	}
	if i := 2; true { // one void's answer is lost on the way, and the result redelivered
		e.inject(faultLost503)
		e.apply(result(t, all[i].p.TransferID, all[i].status))
	}
	for _, o := range all {
		ev := result(t, o.p.TransferID, o.status)
		e.apply(ev)
		e.apply(ev) // every result delivered twice
	}
	for _, o := range all {
		got := e.get(o.p.TransferID)
		want := map[contract.Status]payout.Stage{contract.StatusSucceeded: payout.StageSucceeded, contract.StatusFailed: payout.StageReleased}[o.status]
		voids := e.int(`SELECT count(*) FROM ledger.transactions WHERE type = 'VOID' AND original_transaction_id = $1`, o.p.DebitTransactionID)
		if got.Stage != want || len(e.acks(o.p.TransferID)) != 1 || (o.status == contract.StatusFailed) != (voids == 1) || voids > 1 {
			t.Fatalf("%s %s: stage %s, acks %d, core voids %d", o.p.TransferID, o.status, got.Stage, len(e.acks(o.p.TransferID)), voids)
		}
	}
	if e.clearing() != paid || e.balance(acct) != 100_000_000-paid {
		t.Fatalf("clearing %d, want the paid-out %d; balance %d", e.clearing(), paid, e.balance(acct))
	}
	inFlight := e.int(`SELECT count(*) FROM payout.payouts WHERE stage IN ('DEBITING', 'REQUESTED', 'RELEASING')`)
	if inFlight != 0 {
		t.Fatalf("%d payouts still in flight", inFlight)
	}
}

// The store's compare-and-set: a result moves a REQUESTED payout once, and
// a void releases a RELEASING one once, whatever else races it.
func TestStoreResultsMoveOnlyOnce(t *testing.T) {
	e := newEnv(t)
	store := payout.NewStore(e.pool)
	paid, _ := e.requested(5_000_000, 1_000)
	failed, _ := e.requested(5_000_000, 1_000)
	must := func(name string, moved bool, err error, want bool) {
		t.Helper()
		if err != nil || moved != want {
			t.Fatalf("%s: moved %v, err %v; want %v", name, moved, err, want)
		}
	}
	rid := uuid.NewString()
	ack, _ := payout.Ack(payout.Payout{TransferID: paid.TransferID, Stage: payout.StageSucceeded, ResultEventID: rid, DebitTransactionID: paid.DebitTransactionID}, time.Now())
	moved, err := store.ApplySucceeded(e.ctx, paid.TransferID, rid, ack)
	must("ApplySucceeded", moved, err, true)
	moved, err = store.ApplySucceeded(e.ctx, paid.TransferID, uuid.NewString(), ack)
	must("ApplySucceeded again", moved, err, false)
	moved, err = store.MarkReleasing(e.ctx, paid.TransferID, uuid.NewString(), 0)
	must("MarkReleasing a SUCCEEDED payout", moved, err, false)

	frid := uuid.NewString()
	moved, err = store.MarkReleasing(e.ctx, failed.TransferID, frid, 0)
	must("MarkReleasing", moved, err, true)
	moved, err = store.ApplySucceeded(e.ctx, failed.TransferID, uuid.NewString(), ack)
	must("ApplySucceeded a RELEASING payout", moved, err, false)
	vack, _ := payout.Ack(payout.Payout{TransferID: failed.TransferID, Stage: payout.StageReleased, ResultEventID: frid, VoidTransactionID: uuid.NewString()}, time.Now())
	voidID := uuid.NewString()
	moved, err = store.MarkReleased(e.ctx, failed.TransferID, voidID, vack)
	must("MarkReleased", moved, err, true)
	moved, err = store.MarkReleased(e.ctx, failed.TransferID, uuid.NewString(), vack)
	must("MarkReleased again", moved, err, false)

	if p := e.get(paid.TransferID); p.Stage != payout.StageSucceeded || p.ResultEventID != rid || len(e.acks(paid.TransferID)) != 1 {
		t.Fatalf("paid: %+v, acks %d", p, len(e.acks(paid.TransferID)))
	}
	if p := e.get(failed.TransferID); p.Stage != payout.StageReleased || p.VoidTransactionID != voidID || p.ResultEventID != frid ||
		len(e.acks(failed.TransferID)) != 1 {
		t.Fatalf("failed: %+v, acks %d", p, len(e.acks(failed.TransferID)))
	}
}

// The same result delivered to several consumers at once (a rebalance) and
// the release job at the same time: one void, one ack.
func TestConcurrentResultDeliveriesVoidOnce(t *testing.T) {
	for _, status := range []contract.Status{contract.StatusFailed, contract.StatusSucceeded} {
		t.Run(string(status), func(t *testing.T) {
			e := newEnv(t)
			p, acct := e.requested(5_000_000, 1_000_000)
			ev := result(t, p.TransferID, status)
			var wg sync.WaitGroup
			errs := make(chan error, 9)
			for i := range 9 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if i%3 == 0 {
						errs <- e.svc.ResumeReleases(e.ctx)
						return
					}
					errs <- e.svc.ApplyResult(e.ctx, ev)
				}()
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				if err != nil {
					t.Fatal(err)
				}
			}
			for i := 0; i < 50 && e.get(p.TransferID).Stage == payout.StageReleasing; i++ { // a void that saw 409 in progress
				time.Sleep(10 * time.Millisecond)
				_ = e.svc.ResumeReleases(e.ctx)
			}
			want, balance := payout.StageSucceeded, int64(4_000_000)
			if status == contract.StatusFailed {
				want, balance = payout.StageReleased, 5_000_000
			}
			voids := e.int(`SELECT count(*) FROM ledger.transactions WHERE type = 'VOID' AND original_transaction_id = $1`, p.DebitTransactionID)
			if got := e.get(p.TransferID); got.Stage != want || len(e.acks(p.TransferID)) != 1 || e.balance(acct) != balance ||
				(status == contract.StatusFailed) != (voids == 1) || voids > 1 {
				t.Fatalf("stage %s, acks %d, balance %d, core voids %d", got.Stage, len(e.acks(p.TransferID)), e.balance(acct), voids)
			}
		})
	}
}
