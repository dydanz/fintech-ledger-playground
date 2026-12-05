package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"fintech-ledger-playground/internal/iam/catalog"
	"fintech-ledger-playground/internal/iam/store"
	"fintech-ledger-playground/internal/logger"
)

type fakeSync struct {
	r   store.SyncResult
	err error
}

func (f fakeSync) SyncCatalog(context.Context, []catalog.Entry) (store.SyncResult, error) {
	return f.r, f.err
}

// The iam.catalog event for each outcome of the startup sync, and whether
// iam-api goes on to serve.
func TestSyncCatalogEvents(t *testing.T) {
	cases := []struct {
		name                   string
		sync                   fakeSync
		level, outcome, reason string
		serves                 bool
	}{
		{"changed", fakeSync{r: store.SyncResult{Added: []string{"a.b"}}}, "info", "success", "", true},
		{"cache stale", fakeSync{r: store.SyncResult{Added: []string{"a.b"}}, err: fmt.Errorf("%w: redis down", store.ErrCacheStale)},
			"error", "partial", "cache_stale", true},
		{"failed", fakeSync{err: errors.New("pg down")}, "error", "failure", "sync_failed", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var buf bytes.Buffer
			log := logger.New(&buf, slog.LevelDebug, "iam-api")
			err := syncCatalog(context.Background(), log, c.sync)
			if (err == nil) != c.serves {
				t.Fatalf("err = %v, want serving = %v", err, c.serves)
			}
			var rec map[string]any
			if err := json.Unmarshal([]byte(strings.TrimSpace(buf.String())), &rec); err != nil {
				t.Fatalf("want one JSON line, got %q", buf.String())
			}
			if rec["event"] != "iam.catalog" || rec["level"] != c.level || rec["outcome"] != c.outcome {
				t.Fatalf("event = %v", rec)
			}
			if got, _ := rec["reason"].(string); got != c.reason {
				t.Fatalf("reason = %q, want %q", got, c.reason)
			}
			if _, hasErr := rec["error"]; hasErr != (c.outcome != "success") {
				t.Fatalf("error attached = %v: %v", hasErr, rec)
			}
		})
	}
}
