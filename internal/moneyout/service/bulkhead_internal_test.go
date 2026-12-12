package service

import (
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/routing"
)

// O5.3: a bank middleware's pool holds limits.concurrency calls (else the
// default), each bank its own; rate_per_s is a token bucket holding one
// second's worth.
func TestPools(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	p := newPools(func() time.Time { return now })
	take := func(bmw string, lim routing.CallLimits, def int) bool {
		ok, _ := p.take(bmw, lim, def)
		return ok
	}
	two := routing.CallLimits{Concurrency: 2}
	if !take("a", two, 8) || !take("a", two, 8) || take("a", two, 8) {
		t.Fatal("a's pool of 2 should take 2 calls, not 3")
	}
	if !take("c", routing.CallLimits{}, 1) || take("c", routing.CallLimits{}, 1) {
		t.Fatal("c without limits: the default 1")
	}
	p.give("a")
	if !take("a", two, 8) {
		t.Fatal("a call given back frees a place")
	}
	p.give("x") // never taken: no negative count
	if !take("x", routing.CallLimits{Concurrency: 1}, 8) || take("x", routing.CallLimits{Concurrency: 1}, 8) {
		t.Fatal("x's count went negative")
	}

	rate := routing.CallLimits{RatePerS: 2}
	for i := range 2 {
		if !take("r", rate, 100) {
			t.Fatalf("call %d of the first second's 2 refused", i+1)
		}
	}
	if take("r", rate, 100) {
		t.Fatal("a third call in the same instant: over 2/s")
	}
	now = now.Add(500 * time.Millisecond)
	if !take("r", rate, 100) || take("r", rate, 100) {
		t.Fatal("half a second later: one more")
	}
	now = now.Add(time.Hour)
	for i := range 2 {
		if !take("r", rate, 100) {
			t.Fatalf("after an idle hour, call %d refused", i+1)
		}
	}
	if take("r", rate, 100) {
		t.Fatal("an idle hour saved more than one second's worth")
	}
	slow := routing.CallLimits{RatePerS: 0.5} // burst at least 1
	if !take("s", slow, 100) || take("s", slow, 100) {
		t.Fatal("0.5/s: one call, then none")
	}
}

// O5.3: a time without room is one event when it starts (pool_full or
// rate_limited) and one when a call gets through again, with how many
// takes were refused meanwhile.
func TestPoolEpisodes(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	p := newPools(func() time.Time { return now })
	one := routing.CallLimits{Concurrency: 1}
	if ok, ev := p.take("c", one, 8); !ok || ev != nil {
		t.Fatalf("first take: %v %+v", ok, ev)
	}
	ok, ev := p.take("c", one, 8)
	if ok || ev == nil || ev.reason != "pool_full" || ev.inFlight != 1 || ev.limit != 1 {
		t.Fatalf("full: %v %+v, want the episode's start", ok, ev)
	}
	for range 3 {
		if ok, ev := p.take("c", one, 8); ok || ev != nil {
			t.Fatalf("still full: %v %+v, want no new event", ok, ev)
		}
	}
	p.give("c")
	now = now.Add(2 * time.Second)
	ok, ev = p.take("c", one, 8)
	if !ok || ev == nil || ev.ended == nil || ev.ended.reason != "pool_full" || ev.ended.waited != 4 || now.Sub(ev.ended.since) != 2*time.Second {
		t.Fatalf("room again: %v %+v, want the episode's end after 4 refusals", ok, ev)
	}
	p.give("c")
	if ok, ev := p.take("c", one, 8); !ok || ev != nil {
		t.Fatalf("after the episode: %v %+v", ok, ev)
	}
	rate := routing.CallLimits{RatePerS: 1}
	p.take("r", rate, 8)
	if ok, ev := p.take("r", rate, 8); ok || ev == nil || ev.reason != "rate_limited" {
		t.Fatalf("rate spent: %v %+v", ok, ev)
	}
}
