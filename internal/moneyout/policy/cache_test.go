package policy_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/moneyout/policy"
)

type fakeSource struct {
	mu   sync.Mutex
	ps   []policy.Policy
	down bool
}

func (f *fakeSource) LivePolicies(context.Context, time.Time) ([]policy.Policy, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, fmt.Errorf("dial tcp: %w", syscall.ECONNREFUSED)
	}
	return f.ps, nil
}

func (f *fakeSource) ListenPolicies(context.Context) (policy.Listener, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, fmt.Errorf("dial tcp: %w", syscall.ECONNREFUSED)
	}
	return nil, errors.New("no listener in this fake: poll") // the cache falls back to its interval
}

func (f *fakeSource) set(down bool, ps ...policy.Policy) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down, f.ps = down, ps
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) lines(event string) []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(s.b.String()), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil && m["event"] == event {
			out = append(out, m)
		}
	}
	return out
}

// A database outage keeps the last view (routing goes on with the policies
// it had) and is logged once, however many reloads fail; the reload that
// works again logs the recovery once.
func TestPolicyCacheKeepsLastViewOnOutage(t *testing.T) {
	logs := &syncBuffer{}
	ctx, cancel := context.WithCancel(logger.WithContext(context.Background(), logger.New(logs, slog.LevelDebug, "money-out-middleware")))
	defer cancel()
	pin := policy.Policy{ID: "p1", ClientID: "payments", Kind: policy.Prefer, Rails: []string{"BIFAST"},
		ValidFrom: time.Now().Add(-time.Hour), ValidUntil: time.Now().Add(time.Hour)}
	src := &fakeSource{}
	src.set(false, pin)
	cache := policy.NewCache(src)
	done := make(chan struct{})
	go func() { cache.Run(ctx, 5*time.Millisecond); close(done) }()
	req := policy.Request{ClientID: "payments"}
	wait := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s not seen", what)
			}
		}
	}
	wait("first load", func() bool { return len(cache.Match(req, time.Now())) == 1 })

	src.set(true)
	time.Sleep(60 * time.Millisecond) // about a dozen failed reloads
	if got := cache.Match(req, time.Now()); len(got) != 1 || got[0].ID != "p1" {
		t.Fatalf("during the outage Match = %v, want the last view", got)
	}
	src.set(false) // back, with the policy retired
	wait("recovery", func() bool { return len(cache.Match(req, time.Now())) == 0 })
	cancel()
	<-done

	lines := logs.lines("dependency.call")
	if len(lines) != 2 {
		t.Fatalf("dependency.call lines = %d, want 2 (one failure, one recovery): %v", len(lines), lines)
	}
	if l := lines[0]; l["level"] != "warn" || l["outcome"] != "failure" || l["reason"] != "refused" || l["dependency"] != "postgres" ||
		l["operation"] != "policy_reload" {
		t.Errorf("failure line = %v", l)
	}
	if l := lines[1]; l["level"] != "info" || l["outcome"] != "success" || l["operation"] != "policy_reload" {
		t.Errorf("recovery line = %v", l)
	}
}
