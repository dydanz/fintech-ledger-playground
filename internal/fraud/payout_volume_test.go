package fraud_test

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"fintech-ledger-playground/internal/fraud"
	"fintech-ledger-playground/internal/ledger"
	"fintech-ledger-playground/internal/outbox"
)

// #109: payout debits have their own rule (payout_volume) and don't count
// toward debit_volume; a void takes its original debit out of the window.

func payoutCfg() fraud.Config {
	c := cfg()
	c.PayoutClients = []string{"payout"}
	c.PayoutWindow = time.Hour
	c.PayoutMaxCount = 10
	c.PayoutLimits = map[string]int64{"IDR": 500_000_000}
	return c
}

func newPayoutEvaluator(t *testing.T) *fraud.Evaluator {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { rdb.Close() })
	ev, err := fraud.NewEvaluator(fraud.NewRedisWindowStore(rdb), payoutCfg())
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

func debitBy(id, client string, amount int64, at time.Time) fraud.Settlement {
	return fraud.Settlement{EventID: "ev-" + id, AccountID: "acct-1", TransactionID: id, Type: ledger.Debit,
		Amount: amount, Currency: "IDR", OccurredAt: at, RequestedBy: client}
}

func voidOf(id, original string, amount int64, at time.Time) fraud.Settlement {
	return fraud.Settlement{EventID: "ev-" + id, AccountID: "acct-1", TransactionID: id, Type: ledger.Void,
		Amount: amount, Currency: "IDR", OccurredAt: at, OriginalTransactionID: original}
}

// feed evaluates each settlement in order and returns the decisions that fired.
func feed(t *testing.T, ev *fraud.Evaluator, ss ...fraud.Settlement) []fraud.Decision {
	t.Helper()
	var fired []fraud.Decision
	for _, s := range ss {
		d, ok, err := ev.Evaluate(context.Background(), s)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			fired = append(fired, d)
		}
	}
	return fired
}

func at(min int) time.Time { return t0.Add(time.Duration(min) * time.Minute) }

func TestPayoutDebitsDontCountTowardDebitVolume(t *testing.T) {
	ev := newPayoutEvaluator(t)
	// 49M of purchases, then 300M of payouts: neither rule's limit is passed.
	if fired := feed(t, ev,
		debitBy("buy-1", "payments", 49_000_000, at(0)),
		debitBy("po-1", "payout", 1_000_000, at(1)),
		debitBy("po-2", "payout", 300_000_000, at(2)),
	); len(fired) != 0 {
		t.Fatalf("fired %+v, want nothing", fired)
	}
	// A purchase past 50M still trips debit_volume.
	fired := feed(t, ev, debitBy("buy-2", "payments", 2_000_000, at(3)))
	if len(fired) != 1 || fired[0].Rule != fraud.RuleDebitVolume || fired[0].Sum != 51_000_000 || fired[0].Count != 2 {
		t.Fatalf("fired %+v, want debit_volume over 51M in 2 debits", fired)
	}
}

func TestPayoutVolumeFiresOnItsOwnLimit(t *testing.T) {
	ev := newPayoutEvaluator(t)
	fired := feed(t, ev,
		debitBy("po-1", "payout", 300_000_000, at(0)),
		debitBy("po-2", "payout", 200_000_001, at(1)),
	)
	if len(fired) != 1 {
		t.Fatalf("fired %+v, want one payout_volume", fired)
	}
	d := fired[0]
	if d.Rule != fraud.RulePayoutVolume || d.Currency != "IDR" || d.Sum != 500_000_001 || d.Count != 2 || !d.WindowStart.Equal(at(0)) {
		t.Fatalf("decision %+v", d)
	}
}

func TestPayoutVolumeFiresOnCount(t *testing.T) {
	ev := newPayoutEvaluator(t)
	var ss []fraud.Settlement
	for i := 0; i < 11; i++ {
		ss = append(ss, debitBy("po-"+string(rune('a'+i)), "payout", 1, at(i)))
	}
	fired := feed(t, ev, ss...)
	if len(fired) != 1 || fired[0].Rule != fraud.RulePayoutVolume || fired[0].Count != 11 {
		t.Fatalf("fired %+v, want payout_volume on the 11th payout", fired)
	}
}

// A debit settled before requested_by was on the event is a plain debit.
func TestDebitWithoutRequestedByIsAPlainDebit(t *testing.T) {
	ev := newPayoutEvaluator(t)
	fired := feed(t, ev, debitBy("old", "", 50_000_001, at(0)))
	if len(fired) != 1 || fired[0].Rule != fraud.RuleDebitVolume {
		t.Fatalf("fired %+v, want debit_volume", fired)
	}
}

func TestVoidTakesItsDebitOutOfTheWindow(t *testing.T) {
	ev := newPayoutEvaluator(t)
	// Without the void, 30M + 30M of purchases is over 50M.
	if fired := feed(t, ev,
		debitBy("buy-1", "payments", 30_000_000, at(0)),
		voidOf("void-1", "buy-1", 30_000_000, at(1)),
		debitBy("buy-2", "payments", 30_000_000, at(2)),
	); len(fired) != 0 {
		t.Fatalf("fired %+v: the voided debit still counted", fired)
	}
	// The same for payouts.
	if fired := feed(t, ev,
		debitBy("po-1", "payout", 400_000_000, at(3)),
		voidOf("void-2", "po-1", 400_000_000, at(4)),
		debitBy("po-2", "payout", 400_000_000, at(5)),
	); len(fired) != 0 {
		t.Fatalf("fired %+v: the voided payout still counted", fired)
	}
	// Replayed, or for a transaction that was never in a window: nothing.
	if fired := feed(t, ev, voidOf("void-1", "buy-1", 30_000_000, at(1)), voidOf("void-3", "unknown", 5, at(6))); len(fired) != 0 {
		t.Fatalf("fired %+v on a replayed or unknown void", fired)
	}
	// The debits that weren't voided still count.
	fired := feed(t, ev, debitBy("buy-3", "payments", 20_000_001, at(7)))
	if len(fired) != 1 || fired[0].Rule != fraud.RuleDebitVolume || fired[0].Sum != 50_000_001 || fired[0].Count != 2 {
		t.Fatalf("fired %+v, want debit_volume over buy-2 and buy-3", fired)
	}
}

// The #109 regression run: Rp 1M and Rp 1.2M paid out, Rp 300M failed and
// voided, then another payout. Nothing freezes.
func TestIssue109SequenceFreezesNothing(t *testing.T) {
	ev := newPayoutEvaluator(t)
	if fired := feed(t, ev,
		debitBy("po-1", "payout", 1_000_000, at(0)),
		debitBy("po-2", "payout", 1_200_000, at(0)),
		debitBy("po-3", "payout", 300_000_000, at(1)),
		voidOf("void-3", "po-3", 300_000_000, at(1)),
		debitBy("po-4", "payout", 2_000_000, at(2)),
	); len(fired) != 0 {
		t.Fatalf("fired %+v, want nothing", fired)
	}
}

func TestNewEvaluatorRejectsBadPayoutConfig(t *testing.T) {
	for name, mut := range map[string]func(*fraud.Config){
		"no window":    func(c *fraud.Config) { c.PayoutWindow = 0 },
		"count 0":      func(c *fraud.Config) { c.PayoutMaxCount = 0 },
		"limit 0":      func(c *fraud.Config) { c.PayoutLimits = map[string]int64{"IDR": 0} },
		"empty client": func(c *fraud.Config) { c.PayoutClients = []string{""} },
	} {
		c := payoutCfg()
		mut(&c)
		if _, err := fraud.NewEvaluator(nil, c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// No payout clients: payouts are plain debits, and the payout settings
	// aren't needed.
	c := cfg()
	if _, err := fraud.NewEvaluator(nil, c); err != nil {
		t.Fatalf("no payout clients: %v", err)
	}
}

func TestParseSettlementCarriesRequestedByAndVoids(t *testing.T) {
	enc := func(p ledger.Payload) []byte {
		t.Helper()
		m, err := outbox.Encode(ledger.Event{ID: "ev-1", StreamID: "tx-1", StreamVersion: 3, AccountID: "acct-1",
			Payload: p, TraceID: "4bf92f3577b34da6a3ce929d0e0e4736", OccurredAt: t0}, "ledger-1")
		if err != nil {
			t.Fatal(err)
		}
		return m.Value
	}
	s, ok, err := fraud.ParseSettlement(enc(ledger.TransactionSettled{LedgerSequence: 2, BalanceAfter: 5,
		Type: ledger.Debit, Amount: 5, Currency: "IDR", RequestedBy: "payout"}))
	if err != nil || !ok || s.RequestedBy != "payout" || s.Type != ledger.Debit {
		t.Fatalf("payout debit: %+v %v %v", s, ok, err)
	}
	s, ok, err = fraud.ParseSettlement(enc(ledger.TransactionSettled{LedgerSequence: 3, BalanceAfter: 10,
		Type: ledger.Void, Amount: 5, Currency: "IDR", RequestedBy: "payout", OriginalTransactionID: "tx-0"}))
	if err != nil || !ok || s.Type != ledger.Void || s.OriginalTransactionID != "tx-0" || s.Currency != "IDR" || s.TransactionID != "tx-1" {
		t.Fatalf("void: %+v %v %v", s, ok, err)
	}
}

func TestPayoutFreezeRequestIsPerCurrency(t *testing.T) {
	d := fraud.Decision{Rule: fraud.RulePayoutVolume, AccountID: "acct-1", Currency: "IDR", WindowStart: t0}
	if k := fraud.IdempotencyKey(d); k != "fraud:payout-volume:acct-1:"+strconv.FormatInt(t0.UnixMilli(), 10)+":IDR" {
		t.Fatalf("key = %s", k)
	}
	if r := fraud.Reason(d); !strings.HasPrefix(r, "payout_volume IDR: window from ") || len(r) > 64 {
		t.Fatalf("reason = %q", r)
	}
}
