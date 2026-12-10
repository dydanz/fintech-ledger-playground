package health_test

import (
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/health"
	"fintech-ledger-playground/internal/moneyout/repository"
)

func TestHistogramPercentiles(t *testing.T) {
	var h health.Hist
	if h.Percentile(0.95) != 0 || h.Total() != 0 {
		t.Fatal("empty histogram has a percentile")
	}
	// Bucket edges: a bound belongs to its own bucket (le).
	for d, want := range map[time.Duration]int{0: 0, 100 * time.Millisecond: 0, 101 * time.Millisecond: 1, time.Second: 3,
		59 * time.Second: 9, time.Minute: 9, 5 * time.Minute: 10, time.Hour: 11} {
		if got := health.Bucket(d); got != want {
			t.Errorf("Bucket(%v) = %d, want %d", d, got, want)
		}
	}
	// 90 answers in (500ms, 1s], 10 in (5s, 10s].
	for range 90 {
		h.Add(800 * time.Millisecond)
	}
	for range 10 {
		h.Add(7 * time.Second)
	}
	if h.Total() != 100 {
		t.Fatalf("total = %d", h.Total())
	}
	// p50 is the 50th of 90 in (500ms, 1s]: interpolated inside the bucket.
	if p := h.Percentile(0.5); p <= 500*time.Millisecond || p > time.Second {
		t.Errorf("p50 = %v, want in (500ms, 1s]", p)
	}
	if p := h.Percentile(0.9); p != time.Second {
		t.Errorf("p90 = %v, want 1s (the top of the bucket holding the 90th)", p)
	}
	if p := h.Percentile(0.95); p <= 5*time.Second || p > 10*time.Second {
		t.Errorf("p95 = %v, want in (5s, 10s]", p)
	}
	if p := h.Percentile(1); p != 10*time.Second {
		t.Errorf("p100 = %v", p)
	}
	// Past the last bound only the lower edge is known.
	var slow health.Hist
	slow.Add(time.Hour)
	if p := slow.Percentile(0.99); p != 5*time.Minute {
		t.Errorf("p99 of a +inf answer = %v, want 5m (at least)", p)
	}
	if sum := h.Plus(slow); sum.Total() != 101 {
		t.Errorf("Plus total = %d", sum.Total())
	}
}

var t0 = time.Date(2026, 12, 10, 3, 0, 10, 0, time.UTC)

func at(d time.Duration) *time.Time { x := t0.Add(d); return &x }

func key(bmw string, minute time.Time) health.Key {
	return health.Key{Route: health.Route{BankMiddleware: bmw, Rail: "BIFAST"}, Minute: minute.Truncate(time.Minute)}
}

// An attempt is counted once as a call, once at its first answer, once if it
// became UNKNOWN and once for its final outcome, each in the minute it
// happened, however many times it is folded.
func TestFoldCountsEachAttemptOnce(t *testing.T) {
	a := repository.StatsAttempt{TransferID: "t1", AttemptNo: 1, BankMiddleware: "bmw-a", Rail: "BIFAST", Status: "DISPATCHING", CreatedAt: t0}
	deltas, marks := health.Fold([]repository.StatsAttempt{a})
	if c := deltas[key("bmw-a", t0)]; c == nil || c.Calls != 1 || c.Succeeded != 0 || c.Unknown != 0 || c.FirstAnswer.Total() != 0 {
		t.Fatalf("dispatched: %+v", c)
	}
	if len(marks) != 1 || marks[0].Folded != repository.FoldedCall {
		t.Fatalf("marks = %+v", marks)
	}
	// Timed out (UNKNOWN), then the inquiry answered 50 s later: SUCCEEDED.
	a.Folded = marks[0].Folded
	a.Status, a.UnknownAt = "UNKNOWN", at(25*time.Second)
	deltas, marks = health.Fold([]repository.StatsAttempt{a})
	if c := deltas[key("bmw-a", t0.Add(25*time.Second))]; c == nil || c.Calls != 0 || c.Unknown != 1 {
		t.Fatalf("unknown: %+v", deltas)
	}
	a.Folded = marks[0].Folded
	a.Status, a.ReachedBank, a.FirstAnswerAt, a.FinalAt = "SUCCEEDED", true, at(75*time.Second), at(75*time.Second)
	deltas, marks = health.Fold([]repository.StatsAttempt{a})
	c := deltas[key("bmw-a", t0.Add(75*time.Second))]
	if c == nil || c.Calls != 0 || c.Unknown != 0 || c.Succeeded != 1 || c.FirstAnswer.Total() != 1 || c.Final.Total() != 1 ||
		c.FirstAnswer[health.Bucket(75*time.Second)] != 1 {
		t.Fatalf("final: %+v", deltas)
	}
	if marks[0].Folded != repository.FoldedAll {
		t.Fatalf("folded bits = %b", marks[0].Folded)
	}
	// Folded again: nothing.
	a.Folded = marks[0].Folded
	if deltas, marks = health.Fold([]repository.StatsAttempt{a}); len(deltas) != 0 || len(marks) != 0 {
		t.Fatalf("refold: %+v %+v", deltas, marks)
	}
	// All at once (an attempt the job first sees when it is already final)
	// counts the same.
	b := repository.StatsAttempt{TransferID: "t2", AttemptNo: 1, BankMiddleware: "bmw-a", Rail: "BIFAST", Status: "SUCCEEDED", ReachedBank: true,
		CreatedAt: t0, FirstAnswerAt: at(time.Second), FinalAt: at(time.Second)}
	deltas, _ = health.Fold([]repository.StatsAttempt{b})
	var total health.Counts
	for _, c := range deltas {
		total.Add(*c)
	}
	if total.Calls != 1 || total.Succeeded != 1 || total.Unknown != 0 || total.FirstAnswer.Total() != 1 || total.Final.Total() != 1 {
		t.Fatalf("one pass: %+v", total)
	}
}

// A beneficiary's refusal is a definite failure but not the route's fault:
// it isn't failed_counted. A rail or bank failure is. A failure that never
// reached the bank has no time to final.
func TestBeneficiaryRefusalNotCounted(t *testing.T) {
	mk := func(id, reason string, reached bool) repository.StatsAttempt {
		return repository.StatsAttempt{TransferID: id, AttemptNo: 1, BankMiddleware: "bmw-a", Rail: "BIFAST", Status: "FAILED", Reason: reason,
			ReachedBank: reached, CreatedAt: t0, FirstAnswerAt: at(time.Second), FinalAt: at(time.Second)}
	}
	deltas, _ := health.Fold([]repository.StatsAttempt{
		mk("a", "INVALID_ACCOUNT", true), mk("b", "ACCOUNT_CLOSED", true), mk("c", "NAME_MISMATCH", true),
		mk("d", "RAIL_UNAVAILABLE", true), mk("e", "BANK_REJECTED", true), mk("f", "AUTH_ERROR", false),
	})
	var total health.Counts
	for _, c := range deltas {
		total.Add(*c)
	}
	if total.FailedDefinitive != 6 || total.FailedCounted != 3 || total.Succeeded != 0 {
		t.Fatalf("failed_definitive %d, failed_counted %d", total.FailedDefinitive, total.FailedCounted)
	}
	if total.Final.Total() != 5 {
		t.Fatalf("final_hist samples = %d, want 5 (not the one that never reached the bank)", total.Final.Total())
	}
}
