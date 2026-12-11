package routing

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"fintech-ledger-playground/internal/logger"
)

// Watcher holds the live chain and reloads routing.yaml when it changes
// (P§3.1: reloadable without a code change). A file that doesn't read or
// validate keeps the previous chain, and is logged once (Review Focus 4).
type Watcher struct {
	path    string
	current atomic.Pointer[chains]
	seen    [sha256.Size]byte // the content last acted on, good or bad
	missing bool
	deps    Deps
}

// NewWatcher loads path. At startup there's no previous chain, so a missing
// or invalid file is an error.
func NewWatcher(ctx context.Context, path string, deps ...Deps) (*Watcher, error) {
	var d Deps
	if len(deps) > 0 {
		d = deps[0]
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("routing: %w", err)
	}
	cs, err := parseBoth(b, d)
	if err != nil {
		return nil, err
	}
	c := cs.v1
	w := &Watcher{path: path, seen: sha256.Sum256(b), deps: d}
	w.current.Store(cs)
	log := logger.FromContext(ctx)
	log.InfoContext(ctx, "routing configuration loaded", "event", "transfer.routing_config", "outcome", "success",
		"reason", "loaded", "config_version", c.Version(), "rules", len(c.steps))
	return w, nil
}

// chains are one file's routing v1 and engine v2 chains, swapped together
// on a reload so shadow mode never compares two versions of the file.
type chains struct{ v1, v2 *Chain }

func parseBoth(b []byte, d Deps) (*chains, error) {
	v1, err := ParseMode(b, d, ModeV1)
	if err != nil {
		return nil, err
	}
	v2, err := ParseMode(b, d, ModeV2)
	if err != nil {
		return nil, err
	}
	return &chains{v1, v2}, nil
}

// Chain is the live routing v1 chain. Its Config is the file's, whichever
// engine acts.
func (w *Watcher) Chain() *Chain { return w.current.Load().v1 }

// ChainFor is the live chain of an engine (orchestrator O2.3: shadow mode
// runs both).
func (w *Watcher) ChainFor(m Mode) *Chain {
	if m == ModeV2 {
		return w.current.Load().v2
	}
	return w.current.Load().v1
}

// Run checks the file every interval until ctx ends.
func (w *Watcher) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.Check(ctx)
		}
	}
}

// Check reloads the file if its content changed since the last check. Run
// calls it; tests call it directly. Not safe for concurrent use.
func (w *Watcher) Check(ctx context.Context) {
	log := logger.FromContext(ctx)
	b, err := os.ReadFile(w.path)
	if err != nil {
		if !w.missing {
			w.missing = true
			log.ErrorContext(ctx, "routing configuration unreadable; keeping the live chain", "event", "transfer.routing_config",
				"outcome", "failure", "reason", "unreadable", "config_version", w.Chain().Version(), "error", err)
		}
		return
	}
	w.missing = false
	sum := sha256.Sum256(b)
	if sum == w.seen {
		return
	}
	w.seen = sum
	cs, err := parseBoth(b, w.deps)
	if err != nil {
		log.ErrorContext(ctx, "routing configuration rejected; keeping the live chain", "event", "transfer.routing_config",
			"outcome", "failure", "reason", "invalid_config", "config_version", w.Chain().Version(), "error", err)
		return
	}
	old, c := w.Chain().Version(), cs.v1
	w.current.Store(cs)
	log.InfoContext(ctx, "routing configuration reloaded", "event", "transfer.routing_config", "outcome", "success",
		"reason", "reloaded", "config_version", c.Version(), "previous_version", old, "rules", len(c.steps))
}
