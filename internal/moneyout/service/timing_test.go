//go:build integration

package service_test

import (
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/transfer"
)

// O1.3: an attempt records when MOM first heard from the route and when it
// became final. A timeout is not an answer: it records only when the attempt
// became UNKNOWN, and the inquiry's answer is the first answer.
func TestAttemptTiming(t *testing.T) {
	e := newDispatchEnv(t, dopts{})
	id := e.receiveAt("022", "750965.00")
	e.drive(id, transfer.Succeeded)
	a := e.attempts(id)[0]
	if a.FirstAnswerAt == nil || a.FinalAt == nil || a.UnknownAt != nil || a.FirstAnswerAt.Before(a.CreatedAt) || a.FinalAt.Before(*a.FirstAnswerAt) {
		t.Fatalf("sync success: created %v first %v final %v unknown %v", a.CreatedAt, a.FirstAnswerAt, a.FinalAt, a.UnknownAt)
	}

	slow := newDispatchEnv(t, dopts{timeout: 200 * time.Millisecond})
	slow.banks["bmw-a"].delay = time.Second
	slow.banks["bmw-a"].inquiry = unknownRes
	id = slow.receiveAt("022", "750965.00")
	slow.drive(id, transfer.Unknown)
	a = slow.attempts(id)[0]
	if a.FirstAnswerAt != nil || a.FinalAt != nil || a.UnknownAt == nil {
		t.Fatalf("after the timeout: first %v final %v unknown %v", a.FirstAnswerAt, a.FinalAt, a.UnknownAt)
	}
	// The inquiry answers UNKNOWN (an answer), then SUCCEEDED.
	deadline := time.Now().Add(5 * time.Second)
	for a.FirstAnswerAt == nil && time.Now().Before(deadline) {
		if err := slow.dispatch.RunInquiries(slow.ctx); err != nil {
			t.Fatal(err)
		}
		time.Sleep(30 * time.Millisecond)
		a = slow.attempts(id)[0]
	}
	if a.FirstAnswerAt == nil || a.FinalAt != nil {
		t.Fatalf("after an UNKNOWN inquiry answer: first %v final %v", a.FirstAnswerAt, a.FinalAt)
	}
	first, unknownAt := *a.FirstAnswerAt, *a.UnknownAt
	slow.banks["bmw-a"].mu.Lock()
	slow.banks["bmw-a"].inquiry = succeeded
	slow.banks["bmw-a"].mu.Unlock()
	slow.drive(id, transfer.Succeeded)
	a = slow.attempts(id)[0]
	if a.FinalAt == nil || !a.FirstAnswerAt.Equal(first) || !a.UnknownAt.Equal(unknownAt) || a.FinalAt.Before(first) {
		t.Fatalf("after success: first %v (was %v) unknown %v (was %v) final %v", a.FirstAnswerAt, first, a.UnknownAt, unknownAt, a.FinalAt)
	}
}
