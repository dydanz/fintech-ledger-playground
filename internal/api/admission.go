package api

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"fintech-ledger-playground/internal/logger"
)

// admissionQuiet is how long the shedding must have stopped before an
// admitted request logs that it ended. Admissions and refusals interleave
// while it lasts, so ending it at the first admission would log every
// second request.
const admissionQuiet = time.Second

// Admission caps how many requests are handled at once (#280). A request
// that finds every slot taken waits up to wait for one, then gets 503
// overloaded with Retry-After, before it reads its body or touches Postgres.
// Without it, a burst of client retries after an outage queued thousands of
// requests for 32 database connections: they waited past the client's
// timeout, Tx1 committed for requests whose client had gone, and the pod ran
// out of memory (Chaos Runbook §6.5). A refused request did nothing, so a
// retry with the same Idempotency-Key is safe.
//
// event names the critical event (ledger.admission). It is logged once when
// refusals start and once when they have stopped for admissionQuiet, never
// per request: the access log has each 503.
type Admission struct {
	slots chan struct{}
	wait  time.Duration
	event string

	mu       sync.Mutex
	shedding bool
	since    time.Time // first refusal of this time
	last     time.Time // latest refusal
	refused  int
	now      func() time.Time
}

// NewAdmission allows limit requests at once, each of the others waiting at
// most wait for a slot. limit < 1 turns it off.
func NewAdmission(limit int, wait time.Duration, event string) *Admission {
	a := &Admission{wait: wait, event: event, now: time.Now}
	if limit > 0 {
		a.slots = make(chan struct{}, limit)
	}
	return a
}

// Limit is the number of requests handled at once; 0 when off.
func (a *Admission) Limit() int { return cap(a.slots) }

// Handler is the middleware. Put it on the API groups, not on /healthz or
// /readyz: a pod that sheds load is still alive and ready.
func (a *Admission) Handler() gin.HandlerFunc {
	return func(c *gin.Context) {
		if a.slots == nil {
			c.Next()
			return
		}
		ctx := c.Request.Context()
		if !a.acquire(ctx) {
			if ctx.Err() != nil {
				// The client left while it waited: nobody reads an answer.
				c.Abort()
				return
			}
			a.refuse(ctx)
			// The access log's error field marks the refusal, so its 503s
			// can be told from the service's own (ledger.json).
			_ = c.Error(errOverloaded)
			c.Header("Retry-After", "1")
			abortError(c, http.StatusServiceUnavailable, "overloaded", "too many requests in flight; retry with the same Idempotency-Key")
			return
		}
		defer func() { <-a.slots }()
		a.admitted(ctx)
		c.Next()
	}
}

func (a *Admission) acquire(ctx context.Context) bool {
	select {
	case a.slots <- struct{}{}:
		return true
	default:
	}
	if a.wait <= 0 {
		return false
	}
	t := time.NewTimer(a.wait)
	defer t.Stop()
	select {
	case a.slots <- struct{}{}:
		return true
	case <-t.C:
		return false
	case <-ctx.Done():
		return false
	}
}

// errOverloaded is the access log's error on a refused request.
var errOverloaded = errors.New("overloaded: too many requests in flight")

func (a *Admission) refuse(ctx context.Context) {
	a.mu.Lock()
	now := a.now()
	start := !a.shedding
	if start {
		a.shedding, a.since, a.refused = true, now, 0
	}
	a.last = now
	a.refused++
	a.mu.Unlock()
	if start {
		logger.FromContext(ctx).WarnContext(ctx, "too many requests in flight, refusing new ones", "event", a.event,
			"outcome", "failure", "reason", "overloaded", "limit", a.Limit(), "wait_ms", float64(a.wait.Microseconds())/1000)
	}
}

func (a *Admission) admitted(ctx context.Context) {
	a.mu.Lock()
	if !a.shedding {
		a.mu.Unlock()
		return
	}
	now := a.now()
	if now.Sub(a.last) < admissionQuiet {
		a.mu.Unlock()
		return
	}
	refused, d := a.refused, a.last.Sub(a.since)
	a.shedding = false
	a.mu.Unlock()
	logger.FromContext(ctx).InfoContext(ctx, "requests admitted again", "event", a.event, "outcome", "success",
		"limit", a.Limit(), "refused", refused, "duration_ms", float64(d.Microseconds())/1000)
}
