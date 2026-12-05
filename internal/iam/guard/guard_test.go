package guard_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"fintech-ledger-playground/internal/api"
	"fintech-ledger-playground/internal/api/reqctx"
	"fintech-ledger-playground/internal/iam/access"
	"fintech-ledger-playground/internal/iam/guard"
	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/session"
	"fintech-ledger-playground/internal/token"
)

const (
	code = "iam.profile.read"
	path = "/api/v1/users/profile"
	uid  = "00000000-0000-4000-8000-000000000001"
)

type env struct {
	t    *testing.T
	mr   *miniredis.Miniredis
	rdb  *redis.Client
	r    *gin.Engine
	logs *bytes.Buffer
}

// newEnv serves one route behind Require(code) on the shared base engine,
// so the access log and the error envelope are the services' own.
func newEnv(t *testing.T) *env {
	t.Helper()
	gin.SetMode(gin.TestMode)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1})
	t.Cleanup(func() { rdb.Close() })
	logs := &bytes.Buffer{}
	r, err := api.NewBaseEngine(logger.New(logs, slog.LevelDebug, "test"), nil, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	r.GET(path, guard.New(rdb).Require(code), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"user_id":    c.GetString(reqctx.UserIDKey),
			"access":     guard.Access(c),
			"token_hash": c.GetString(reqctx.TokenHashKey),
		})
	})
	return &env{t: t, mr: mr, rdb: rdb, r: r, logs: logs}
}

// login creates a 6 h session for uid whose access set holds codes, as
// iam-api's login does.
func (e *env) login(ttl time.Duration, codes ...string) string {
	e.t.Helper()
	tok, err := token.Generate()
	if err != nil {
		e.t.Fatal(err)
	}
	ctx := context.Background()
	if err := session.NewRedisStore(e.rdb).Create(ctx, token.Hash(tok), uid, ttl); err != nil {
		e.t.Fatal(err)
	}
	if err := access.New(e.rdb).Replace(ctx, uid, codes, 0); err != nil {
		e.t.Fatal(err)
	}
	return tok
}

func (e *env) get(authorization string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	w := httptest.NewRecorder()
	e.r.ServeHTTP(w, req)
	return w
}

func (e *env) lines() []map[string]any {
	e.t.Helper()
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(e.logs.String()), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			e.t.Fatalf("log line is not JSON: %q", l)
		}
		out = append(out, m)
	}
	return out
}

// event returns the single line with event == name, failing if there are
// none or several.
func (e *env) event(name string) map[string]any {
	e.t.Helper()
	var found []map[string]any
	for _, m := range e.lines() {
		if m["event"] == name {
			found = append(found, m)
		}
	}
	if len(found) != 1 {
		e.t.Fatalf("%d %s events, want 1; logs:\n%s", len(found), name, e.logs.String())
	}
	return found[0]
}

func (e *env) noEvent(name string) {
	e.t.Helper()
	for _, m := range e.lines() {
		if m["event"] == name {
			e.t.Fatalf("unexpected %s event: %v", name, m)
		}
	}
}

func (e *env) accessLine() map[string]any {
	e.t.Helper()
	for _, m := range e.lines() {
		if m["message"] == "http_request" {
			return m
		}
	}
	e.t.Fatalf("no access log line; logs:\n%s", e.logs.String())
	return nil
}

// noSecrets: neither the token nor its hash is ever logged (logging §6).
func (e *env) noSecrets(tok string) {
	e.t.Helper()
	if s := e.logs.String(); strings.Contains(s, tok) || strings.Contains(s, token.Hash(tok)) {
		e.t.Fatal("the token or its hash is in the logs")
	}
}

func want(t *testing.T, m map[string]any, kv ...string) {
	t.Helper()
	for i := 0; i < len(kv); i += 2 {
		if got, _ := m[kv[i]].(string); got != kv[i+1] {
			t.Errorf("%s = %q, want %q (line %v)", kv[i], got, kv[i+1], m)
		}
	}
}

func errorCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var b struct {
		Error struct{ Code string } `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil {
		t.Fatalf("body %q: %v", w.Body.String(), err)
	}
	return b.Error.Code
}

func TestGuardAllows(t *testing.T) {
	e := newEnv(t)
	tok := e.login(6*time.Hour, code, "iam.profile.update")
	w := e.get("Bearer " + tok)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d, want 200: %s", w.Code, w.Body)
	}
	var b map[string]string
	_ = json.Unmarshal(w.Body.Bytes(), &b)
	if b["user_id"] != uid || b["access"] != code || b["token_hash"] != token.Hash(tok) {
		t.Fatalf("handler saw %v, want user_id, access and token_hash set", b)
	}
	e.noEvent("iam.authz")
	e.noSecrets(tok)
}

func TestGuardForbidsWithoutCode(t *testing.T) {
	e := newEnv(t)
	tok := e.login(6*time.Hour, "iam.profile.update")
	w := e.get("Bearer " + tok)
	if w.Code != http.StatusForbidden || errorCode(t, w) != "forbidden" {
		t.Fatalf("status %d %s, want 403 forbidden", w.Code, w.Body)
	}
	ev := e.event("iam.authz")
	want(t, ev, "outcome", "denied", "reason", "not_granted", "access", code, "user_id", uid, "level", "warn")
	e.noSecrets(tok)

	// A user whose set is the empty placeholder is refused the same way.
	e.logs.Reset()
	tok = e.login(6 * time.Hour)
	if w := e.get("Bearer " + tok); w.Code != http.StatusForbidden {
		t.Fatalf("empty access set: status %d, want 403", w.Code)
	}
}

func TestGuardNoSession401(t *testing.T) {
	e := newEnv(t)
	tok, _ := token.Generate() // well formed, never logged in
	w := e.get("Bearer " + tok)
	if w.Code != http.StatusUnauthorized || errorCode(t, w) != "invalid_token" {
		t.Fatalf("status %d %s, want 401 invalid_token", w.Code, w.Body)
	}
	if h := w.Header().Get("WWW-Authenticate"); h != `Bearer realm="auth-api", error="invalid_token"` {
		t.Fatalf("WWW-Authenticate = %q", h)
	}
	want(t, e.event("iam.authz"), "outcome", "denied", "reason", "invalid_or_expired", "access", code)
	e.noSecrets(tok)
}

// Missing and malformed tokens are refused before Redis: with Redis down
// they still get 401, not 503.
func TestGuardMissingOrMalformedToken401(t *testing.T) {
	for _, tc := range []struct{ name, header, reason string }{
		{"missing", "", "missing_token"},
		{"not bearer", "Basic abc", "missing_token"},
		{"malformed", "Bearer not-a-token", "malformed_token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.mr.Close()
			w := e.get(tc.header)
			if w.Code != http.StatusUnauthorized || errorCode(t, w) != "unauthorized" {
				t.Fatalf("status %d %s, want 401 unauthorized", w.Code, w.Body)
			}
			if h := w.Header().Get("WWW-Authenticate"); h != `Bearer realm="auth-api"` {
				t.Fatalf("WWW-Authenticate = %q", h)
			}
			want(t, e.event("iam.authz"), "outcome", "denied", "reason", tc.reason)
		})
	}
}

// After 30 min + 1 s without a request the session is refused, though it
// has 5 h 29 min left (TRD §5.2).
func TestGuardIdleExpired401(t *testing.T) {
	e := newEnv(t)
	tok := e.login(6*time.Hour, code)
	e.mr.FastForward(session.IdleTimeout + time.Second)
	if left := e.mr.TTL(session.KeyPrefix + token.Hash(tok)); left < 5*time.Hour+29*time.Minute {
		t.Fatalf("session TTL %v: the test needs it alive", left)
	}
	w := e.get("Bearer " + tok)
	if w.Code != http.StatusUnauthorized || errorCode(t, w) != "invalid_token" {
		t.Fatalf("status %d %s, want 401 invalid_token", w.Code, w.Body)
	}
	want(t, e.event("iam.authz"), "outcome", "denied", "reason", "idle_timeout", "user_id", uid)
}

// The idle key is written at most once a minute per session: a request
// refreshes it only when it has less than 29 min left.
func TestGuardRefreshesIdleAtMostOncePerMinute(t *testing.T) {
	e := newEnv(t)
	tok := e.login(6*time.Hour, code)
	idle := session.IdlePrefix + token.Hash(tok)

	e.mr.FastForward(2 * time.Minute)
	if w := e.get("Bearer " + tok); w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	if got := e.mr.TTL(idle); got != session.IdleTimeout {
		t.Fatalf("idle TTL after a request = %v, want %v", got, session.IdleTimeout)
	}

	e.mr.FastForward(10 * time.Second)
	if w := e.get("Bearer " + tok); w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	if got := e.mr.TTL(idle); got != session.IdleTimeout-10*time.Second {
		t.Fatalf("idle TTL after a second request 10 s later = %v, want it unchanged (%v)", got, session.IdleTimeout-10*time.Second)
	}

	e.mr.FastForward(51 * time.Second) // 28 min 59 s left
	if w := e.get("Bearer " + tok); w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	if got := e.mr.TTL(idle); got != session.IdleTimeout {
		t.Fatalf("idle TTL with 28m59s left = %v, want it refreshed to %v", got, session.IdleTimeout)
	}
}

// Near the end of a session the idle key is never pushed past it.
func TestGuardIdleNeverOutlivesSession(t *testing.T) {
	e := newEnv(t)
	tok := e.login(10*time.Minute, code)
	e.mr.FastForward(2 * time.Minute)
	if w := e.get("Bearer " + tok); w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	idle, sess := e.mr.TTL(session.IdlePrefix+token.Hash(tok)), e.mr.TTL(session.KeyPrefix+token.Hash(tok))
	if idle <= 0 || idle > sess {
		t.Fatalf("idle TTL %v, session TTL %v: idle must be in (0, session]", idle, sess)
	}
}

// A live session without an access set (made before the access cache, or
// the key was lost) is sent back to log in, which rebuilds the set. A 403
// would wrongly tell the user they lack the access.
func TestGuardNoAccessSet401(t *testing.T) {
	e := newEnv(t)
	tok := e.login(6*time.Hour, code)
	e.mr.Del(access.KeyPrefix + uid)
	w := e.get("Bearer " + tok)
	if w.Code != http.StatusUnauthorized || errorCode(t, w) != "invalid_token" {
		t.Fatalf("status %d %s, want 401 invalid_token", w.Code, w.Body)
	}
	want(t, e.event("iam.authz"), "outcome", "denied", "reason", "no_access_set", "user_id", uid)
}

// Fail closed: with Redis unreachable the answer is 503, never 200.
func TestGuardRedisDown503(t *testing.T) {
	e := newEnv(t)
	tok := e.login(6*time.Hour, code)
	e.mr.Close()
	w := e.get("Bearer " + tok)
	if w.Code != http.StatusServiceUnavailable || errorCode(t, w) != "session_store_unavailable" {
		t.Fatalf("status %d %s, want 503 session_store_unavailable", w.Code, w.Body)
	}
	want(t, e.event("iam.authz"), "outcome", "failure", "reason", "session_store_error", "level", "error")
	e.noSecrets(tok)
}

func TestRequireUnknownCodePanics(t *testing.T) {
	g := guard.New(nil)
	for _, c := range []string{"no.such.code", "auth.login" /* public */, "page.monitor" /* page */, "console.proxy.auth_login" /* proxied */} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Require(%q) didn't panic", c)
				}
			}()
			g.Require(c)
		}()
	}
}

func TestAccessLogHasCode(t *testing.T) {
	e := newEnv(t)
	tok := e.login(6*time.Hour, code)
	if w := e.get("Bearer " + tok); w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	want(t, e.accessLine(), "access", code, "user_id", uid)

	// A refused request is in the access log without an access code.
	e.logs.Reset()
	e.mr.Del(access.KeyPrefix + uid)
	_ = access.New(e.rdb).Replace(context.Background(), uid, []string{"iam.profile.update"}, 0)
	if w := e.get("Bearer " + tok); w.Code != http.StatusForbidden {
		t.Fatalf("status %d, want 403", w.Code)
	}
	if a, ok := e.accessLine()["access"]; ok {
		t.Fatalf("access log of a refused request has access = %v", a)
	}
}
