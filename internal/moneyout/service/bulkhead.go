package service

import (
	"context"
	"sync"
	"time"

	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/moneyout/routing"
)

// Bulkheads (orchestrator O5.3, T§9.5): every bank middleware has its own
// pool of calls in flight (limits.concurrency, else the dispatcher's
// Concurrency) and, when it sets one, a rate (limits.rate_per_s, a token
// bucket holding one second's worth). Transfers and status inquiries share
// the pool. A call that finds its pool full isn't made: the transfer or
// inquiry waits for a later run. And a run doesn't wait for its slowest
// calls (DispatchConfig.RunWait), so a bank holding calls for seconds
// delays only its own transfers.

// poolRetry is how soon a transfer whose route's pool is full is expected
// to be tried again (the dispatcher runs every 200 ms; a pool frees within
// a call): if waiting that long would miss its class's target or its
// deadline (waitFits), it takes the next route that has room instead.
const poolRetry = time.Second

// poolRecheck is when a transfer waiting for a full pool comes up again
// (next_dispatch_at), about one dispatcher run: until then it holds no
// place in a run's batch, and it goes behind the transfers routed before
// it came back. Without it, a batch's worth of transfers waiting for one
// slow bank filled every run's batch (ListDispatchable takes the oldest
// by updated_at), and no other bank's transfer went out (O6.2).
const poolRecheck = 200 * time.Millisecond

type pools struct {
	mu       sync.Mutex
	inFlight map[string]int
	buckets  map[string]*bucket
	limited  map[string]*episode // bank middlewares whose last take found no room
	now      func() time.Time
}

// episode is a bank middleware's time without room, logged once when it
// starts and once when it ends (transfer.bulkhead).
type episode struct {
	reason string // pool_full or rate_limited
	since  time.Time
	waited int // takes refused
}

// poolEvent is a change worth logging: an episode started (reason set) or
// ended (ended set).
type poolEvent struct {
	bmw      string
	reason   string
	ended    *episode
	inFlight int
	limit    int
	rate     float64
}

type bucket struct {
	tokens float64
	at     time.Time
}

func newPools(now func() time.Time) *pools {
	return &pools{inFlight: map[string]int{}, buckets: map[string]*bucket{}, limited: map[string]*episode{}, now: now}
}

// take reserves a call to bmw under lim (def: the concurrency without its
// own): false when its pool is full or its rate spent for now. ev is set
// when bmw's episode without room starts or ends.
func (p *pools) take(bmw string, lim routing.CallLimits, def int) (ok bool, ev *poolEvent) {
	p.mu.Lock()
	defer p.mu.Unlock()
	limit := lim.Concurrency
	if limit <= 0 {
		limit = def
	}
	refuse := func(reason string) (bool, *poolEvent) {
		if e := p.limited[bmw]; e != nil {
			e.waited++
			return false, nil
		}
		p.limited[bmw] = &episode{reason: reason, since: p.now(), waited: 1}
		return false, &poolEvent{bmw: bmw, reason: reason, inFlight: p.inFlight[bmw], limit: limit, rate: lim.RatePerS}
	}
	if p.inFlight[bmw] >= limit {
		return refuse("pool_full")
	}
	if lim.RatePerS > 0 {
		burst := max(1, lim.RatePerS)
		now := p.now()
		b := p.buckets[bmw]
		if b == nil {
			b = &bucket{tokens: burst, at: now}
			p.buckets[bmw] = b
		}
		b.tokens = min(burst, b.tokens+now.Sub(b.at).Seconds()*lim.RatePerS)
		b.at = now
		if b.tokens < 1 {
			return refuse("rate_limited")
		}
		b.tokens--
	}
	p.inFlight[bmw]++
	if e := p.limited[bmw]; e != nil {
		delete(p.limited, bmw)
		ev = &poolEvent{bmw: bmw, ended: e, inFlight: p.inFlight[bmw], limit: limit, rate: lim.RatePerS}
	}
	return true, ev
}

// take reserves a call to bmw under its live limits, logging the start
// and end of a time without room (transfer.bulkhead, O5.3).
func (d *Dispatch) take(ctx context.Context, bmw string) bool {
	ok, ev := d.pools.take(bmw, d.limits(bmw), d.cfg.Concurrency)
	if ev == nil {
		return ok
	}
	log := logger.FromContext(ctx)
	if ev.ended != nil {
		log.InfoContext(ctx, "bank middleware has room for calls again", "event", "transfer.bulkhead", "outcome", "success",
			"reason", "pool_available", "bank_middleware", bmw, "in_flight", ev.inFlight, "limit", ev.limit, "rate_per_s", ev.rate,
			"limited_reason", ev.ended.reason, "waited", ev.ended.waited, "duration_ms", float64(d.pools.now().Sub(ev.ended.since).Microseconds())/1000)
		return ok
	}
	log.WarnContext(ctx, "bank middleware has no room for calls", "event", "transfer.bulkhead", "outcome", "failure",
		"reason", ev.reason, "bank_middleware", bmw, "in_flight", ev.inFlight, "limit", ev.limit, "rate_per_s", ev.rate)
	return ok
}

// give returns a call reserved with take.
func (p *pools) give(bmw string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inFlight[bmw] > 0 {
		p.inFlight[bmw]--
	}
}

// limits is the bank middleware's bulkhead in the live routing.yaml.
func (d *Dispatch) limits(bmw string) routing.CallLimits {
	return d.routes.Chain().Config().CallLimits(bmw)
}

// callCtx bounds one call to bmw by its limits.timeout, when it has one;
// MOM_BMW_TIMEOUT (the HTTP client's) bounds every call.
func (d *Dispatch) callCtx(ctx context.Context, bmw string) (context.Context, context.CancelFunc) {
	if t := d.limits(bmw).Timeout; t > 0 {
		return context.WithTimeout(ctx, t)
	}
	return ctx, func() {}
}

// runAll runs f for each of n items, each in its own goroutine, and returns
// once all are done or RunWait has passed (0: once all are done): the
// calls still out finish in the background, holding their transfers
// (DISPATCHING, or an inquiry claimed), so no later run picks them again.
// The error is the first of those done by then.
func (d *Dispatch) runAll(ctx context.Context, n int, f func(i int) error) error {
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		first error
	)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := f(i); err != nil {
				mu.Lock()
				if first == nil {
					first = err
				}
				mu.Unlock()
			}
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	if d.cfg.RunWait > 0 {
		t := time.NewTimer(d.cfg.RunWait)
		defer t.Stop()
		select {
		case <-done:
		case <-t.C:
		case <-ctx.Done():
		}
	} else {
		<-done
	}
	mu.Lock()
	defer mu.Unlock()
	return first
}
