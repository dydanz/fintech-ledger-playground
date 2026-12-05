package console_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"fintech-ledger-playground/internal/console"
	"fintech-ledger-playground/internal/logger"
)

// events returns the events named name in the log.
func events(logs *bytes.Buffer, name string) []map[string]any {
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil && m["event"] == name {
			out = append(out, m)
		}
	}
	return out
}

// accessEvents returns the console.access events (the Host check).
func accessEvents(logs *bytes.Buffer) []map[string]any { return events(logs, "console.access") }

// The ops routes need a session holding their access codes, checked by the
// guard (TRD §6.2). Every refusal is one iam.authz event; ledger-api is
// never read for a refused caller.
func TestOpsRoutesNeedTheOpsAccess(t *testing.T) {
	ended := "ended-session-token-00000000000000000000000" // well formed, no session
	for _, c := range []struct {
		name   string
		bearer string
		status int
		code   string
		reason string
	}{
		{"no token", "", 401, "unauthorized", "missing_token"},
		{"ended session", ended, 401, "invalid_token", "invalid_or_expired"},
		{"customer without ops access", userTok, 403, "forbidden", "not_granted"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newOpsEnv(t)
			for _, path := range []string{"/console/api/ops/monitor", "/console/api/ops/transactions", "/console/api/ops/transactions/" + txRecovered,
				"/console/api/ops/accounts", "/console/api/ops/accounts/a1"} {
				code, m := e.getAs(t, c.bearer, path)
				if code != c.status || dig(m, "error", "code") != c.code {
					t.Fatalf("%s: %d %v, want %d %s", path, code, m, c.status, c.code)
				}
			}
			if n := e.ledger.hit("/internal/v1/stats") + e.ledger.hit("/internal/v1/transactions") + e.ledger.hit("/internal/v1/accounts"); n != 0 {
				t.Fatalf("ledger-api read %d times for a refused caller", n)
			}
			evs := events(e.logs, "iam.authz")
			if len(evs) != 5 {
				t.Fatalf("%d iam.authz events for 5 refusals:\n%s", len(evs), e.logs)
			}
			ev := evs[0]
			if ev["outcome"] != "denied" || ev["reason"] != c.reason || ev["level"] != "warn" {
				t.Fatalf("event = %v", ev)
			}
			if c.reason == "not_granted" && (ev["user_id"] != userA || ev["access"] != "console.ops.monitor.read") {
				t.Fatalf("not_granted event without the user or the code: %v", ev)
			}
			if c.bearer != "" && strings.Contains(e.logs.String(), c.bearer) {
				t.Fatalf("the token was logged:\n%s", e.logs)
			}
		})
	}
}

// A granted request is in the access log with the user and the code, and
// iam-api isn't asked: the guard reads Redis (requireOps called iam-api's
// profile on every request).
func TestOpsUserIsAllowedAndAttributed(t *testing.T) {
	e := newOpsEnv(t)
	if code, m := e.get(t, "/console/api/ops/monitor"); code != 200 {
		t.Fatalf("ops user: %d %v", code, m)
	}
	if evs := events(e.logs, "iam.authz"); len(evs) != 0 {
		t.Fatalf("iam.authz events for a granted request: %v", evs)
	}
	var access map[string]any
	for _, l := range strings.Split(strings.TrimSpace(e.logs.String()), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil && m["message"] == "http_request" && m["path"] == "/console/api/ops/monitor" {
			access = m
		}
	}
	if access == nil || access["user_id"] != opsUser || access["access"] != "console.ops.monitor.read" {
		t.Fatalf("access log line = %v, want user_id %s and access console.ops.monitor.read", access, opsUser)
	}
	if e.auth.calls != 0 {
		t.Fatalf("iam-api called %d times for an ops request, want 0", e.auth.calls)
	}
}

// Access is checked on every request, before the 2 s cache: a cached
// answer is never served to someone who may not see it.
func TestOpsCacheDoesNotBypassTheAccessCheck(t *testing.T) {
	e := newOpsEnv(t)
	if code, _ := e.get(t, "/console/api/ops/monitor"); code != 200 {
		t.Fatal("ops user refused")
	}
	if code, _ := e.getAs(t, userTok, "/console/api/ops/monitor"); code != 403 {
		t.Fatalf("customer got %d from the cache, want 403", code)
	}
}

// Fail closed: with the session store unreachable, the ops routes answer
// 503 and ledger-api isn't read.
func TestOpsWithRedisDownIs503(t *testing.T) {
	e := newOpsEnv(t)
	e.mr.Close()
	code, m := e.get(t, "/console/api/ops/monitor")
	if code != 503 || dig(m, "error", "code") != "session_store_unavailable" {
		t.Fatalf("redis down: %d %v, want 503 session_store_unavailable", code, m)
	}
	if n := e.ledger.hit("/internal/v1/stats"); n != 0 {
		t.Fatalf("ledger-api read %d times with the session store down", n)
	}
	if evs := events(e.logs, "iam.authz"); len(evs) != 1 || evs[0]["outcome"] != "failure" || evs[0]["reason"] != "session_store_error" {
		t.Fatalf("events = %v", evs)
	}
}

// The console's own routes need a guard: without one it refuses to start
// rather than serve them unchecked.
func TestRouterWithoutGuardFails(t *testing.T) {
	_, err := console.NewRouter(console.Deps{Logger: logger.New(&bytes.Buffer{}, slog.LevelDebug, "ledger-console"), Web: builtApp(),
		Auth:   console.Upstream{Name: "iam-api", BaseURL: "http://iam-api.test"},
		Ledger: console.Upstream{Name: "ledger-api", BaseURL: "http://ledger-api.test"}})
	if err == nil {
		t.Fatal("NewRouter served /ops and /me without a guard")
	}
}

// Only the allowed Host headers are served (a DNS-rebinding page would send
// its own host). The health checks are exempt.
func TestAllowedHosts(t *testing.T) {
	gin.SetMode(gin.TestMode)
	logs := &bytes.Buffer{}
	r, err := console.NewRouter(console.Deps{Logger: logger.New(logs, slog.LevelDebug, "ledger-console"), Web: builtApp(),
		AllowedHosts: []string{"localhost:8090", "127.0.0.1:8090"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		host, path string
		status     int
	}{
		{"localhost:8090", "/", 200},
		{"127.0.0.1:8090", "/accounts", 200},
		{"LOCALHOST:8090", "/", 200},
		{"evil.example:8090", "/", 403},
		{"evil.example", "/console/api/ops/monitor", 403},
		{"localhost:9999", "/", 403},
		{"evil.example", "/healthz", 200},
	} {
		req := httptest.NewRequest("GET", c.path, nil)
		req.Host = c.host
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != c.status {
			t.Fatalf("Host %s %s: %d, want %d", c.host, c.path, w.Code, c.status)
		}
		if c.status == 403 && !strings.Contains(w.Body.String(), "host_not_allowed") {
			t.Fatalf("Host %s: body %s", c.host, w.Body)
		}
	}
	evs := accessEvents(logs)
	if len(evs) != 3 || evs[0]["reason"] != "host_not_allowed" || evs[0]["outcome"] != "denied" {
		t.Fatalf("events = %v", evs)
	}
	if strings.Contains(logs.String(), "evil.example") {
		t.Fatalf("the caller-supplied host was logged:\n%s", logs)
	}
}
