package policy

import (
	"context"
	"sync"
	"time"

	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/startup"
)

// Listener waits for a NOTIFY on the policy channel: true when one came,
// false when d passed without one.
type Listener interface {
	Wait(ctx context.Context, d time.Duration) (bool, error)
	Close()
}

// Source is where the cache reads policies (repository.Store).
type Source interface {
	LivePolicies(ctx context.Context, now time.Time) ([]Policy, error)
	ListenPolicies(ctx context.Context) (Listener, error)
}

// Cache is one instance's copy of the live policies (T§7.2): reloaded
// every MOM_POLICY_RELOAD and on each NOTIFY policy_changed, so a change
// applies within about a second without a restart. Routing reads it and
// never queries (O4.2). A failed reload keeps the last view.
type Cache struct {
	src     Source
	now     func() time.Time
	mu      sync.RWMutex
	all     []Policy
	loaded  time.Time
	failing bool
}

// NewCache returns an empty cache; Run loads it.
func NewCache(src Source) *Cache { return &Cache{src: src, now: time.Now} }

// Reload reads the live policies now.
func (c *Cache) Reload(ctx context.Context) error {
	now := c.now()
	ps, err := c.src.LivePolicies(ctx, now)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.all, c.loaded = ps, now
	c.mu.Unlock()
	return nil
}

// Match is Match over the cached policies.
func (c *Cache) Match(r Request, t time.Time) []Policy {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return Match(c.all, r, t)
}

// All is every cached policy (live or not valid yet).
func (c *Cache) All() []Policy {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return append([]Policy(nil), c.all...)
}

// LoadedAt is when the cached view was read; zero before the first load.
func (c *Cache) LoadedAt() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.loaded
}

// Run reloads until ctx ends: at once, then on every NOTIFY and at least
// every interval. Without a listening connection it polls, and tries to
// listen again at each reload. A failed reload is logged once per outage
// (dependency.call, operation policy_reload) and the last view
// stays; the reload that works again logs its recovery.
func (c *Cache) Run(ctx context.Context, every time.Duration) {
	var l Listener
	defer func() {
		if l != nil {
			l.Close()
		}
	}()
	for ctx.Err() == nil {
		start := time.Now()
		if l == nil { // listen before reading, so no change falls between the two
			l, _ = c.src.ListenPolicies(ctx) // without it the interval still reloads; tried again next round
		}
		c.report(ctx, c.Reload(ctx), start)
		if l == nil {
			select {
			case <-ctx.Done():
			case <-time.After(every):
			}
			continue
		}
		if _, werr := l.Wait(ctx, every); werr != nil && ctx.Err() == nil {
			l.Close() // the connection is gone: listen again on the next round
			l = nil
		}
	}
}

func (c *Cache) report(ctx context.Context, err error, start time.Time) {
	if ctx.Err() != nil {
		return
	}
	log := logger.FromContext(ctx)
	ms := float64(time.Since(start).Microseconds()) / 1000
	switch {
	case err != nil && !c.failing:
		c.failing = true
		reason := startup.ConnectReason(err)
		if reason != "timeout" && reason != "refused" {
			reason = "unknown"
		}
		log.WarnContext(ctx, "client policies not reloaded; keeping the last view", "event", "dependency.call", "outcome", "failure",
			"reason", reason, "dependency", "postgres", "operation", "policy_reload", "duration_ms", ms, "error", err)
	case err == nil && c.failing:
		c.failing = false
		log.InfoContext(ctx, "client policies reloaded again", "event", "dependency.call", "outcome", "success",
			"dependency", "postgres", "operation", "policy_reload", "duration_ms", ms)
	}
}
