package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"fintech-ledger-playground/internal/api"
	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/repository"
	"fintech-ledger-playground/internal/service"
	"fintech-ledger-playground/internal/token"
)

// #111: auth-api's catalogued events (.claude/rules/observability-logging.md)
// carry event, outcome and reason on every path, at the catalog's level.

var errPG = errors.New("pg: connection reset")

// events returns every log line with the given event, after checking that no
// line holds one of the secrets (password, email, raw token).
func (h *harness) events(name string, secrets ...string) []map[string]any {
	h.t.Helper()
	var found []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(h.logs.String()), "\n") {
		for _, sec := range secrets {
			if sec != "" && strings.Contains(line, sec) {
				h.t.Fatalf("log line contains a secret:\n%s", line)
			}
		}
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) == nil && rec["event"] == name {
			found = append(found, rec)
		}
	}
	return found
}

// one returns the only event with that name, logged since the buffer was
// last reset.
func (h *harness) one(name string, secrets ...string) map[string]any {
	h.t.Helper()
	got := h.events(name, secrets...)
	if len(got) != 1 {
		h.t.Fatalf("%d %s events, want 1:\n%s", len(got), name, h.logs)
	}
	return got[0]
}

// is checks level, outcome and reason ("" for none), and that an error is
// attached exactly on failure and partial, except for a failure that has no
// underlying error (no_open_record: the update found no row).
func is(t *testing.T, rec map[string]any, level, outcome, reason string) {
	t.Helper()
	if rec["level"] != level || rec["outcome"] != outcome {
		t.Fatalf("level %v outcome %v, want %s %s: %v", rec["level"], rec["outcome"], level, outcome, rec)
	}
	if got, _ := rec["reason"].(string); got != reason {
		t.Fatalf("reason %q, want %q: %v", got, reason, rec)
	}
	wantErr := (outcome == "failure" && reason != "no_open_record") || outcome == "partial"
	if _, hasErr := rec["error"]; hasErr != wantErr {
		t.Fatalf("error attached = %v on outcome %s: %v", hasErr, outcome, rec)
	}
}

func hasUser(t *testing.T, rec map[string]any, want bool) {
	t.Helper()
	if uid, _ := rec["user_id"].(string); (uid != "") != want {
		t.Fatalf("user_id = %q, want present=%v: %v", uid, want, rec)
	}
}

const (
	evEmail = "event-user@example.com"
	evPw    = "event-password-1"
)

func (h *harness) register(email, pw string) int {
	return h.do("POST", "/api/v1/auth/register", "", map[string]string{"email": email, "password": pw}).Code
}

func (h *harness) loginCode(email, pw string) int {
	r, _ := h.login(email, pw)
	return r.code
}

func TestRegisterEvents(t *testing.T) {
	h := newHarness(t)

	if c := h.register(evEmail, evPw); c != http.StatusCreated {
		t.Fatalf("register = %d", c)
	}
	rec := h.one("auth.register", evPw, evEmail)
	is(t, rec, "info", "success", "")
	hasUser(t, rec, true)

	h.logs.Reset()
	if c := h.register("Event-User@example.com", evPw); c != http.StatusConflict {
		t.Fatalf("duplicate = %d", c)
	}
	rec = h.one("auth.register", evPw, "event-user@example.com", "Event-User@example.com")
	is(t, rec, "warn", "denied", "email_taken")
	hasUser(t, rec, false)

	h.logs.Reset()
	if c := h.register("short@example.com", "short"); c != http.StatusBadRequest {
		t.Fatalf("short password = %d", c)
	}
	is(t, h.one("auth.register", "short@example.com"), "warn", "denied", "invalid_input")

	h.logs.Reset()
	h.users.failCreate = errPG
	if c := h.register("pg@example.com", evPw); c != http.StatusInternalServerError {
		t.Fatalf("pg down = %d", c)
	}
	is(t, h.one("auth.register", evPw, "pg@example.com"), "error", "failure", "pg_error")
	h.users.failCreate = nil

	// A body the handler can't bind never reaches the service: the access
	// log's 400 is its only record.
	h.logs.Reset()
	if c := h.register("not-an-email", evPw); c != http.StatusBadRequest {
		t.Fatalf("bad email = %d", c)
	}
	if n := len(h.events("auth.register")); n != 0 {
		t.Fatalf("%d auth.register events for an unbound request, want 0", n)
	}
}

func TestLoginEvents(t *testing.T) {
	h := newHarness(t)
	if c := h.register(evEmail, evPw); c != http.StatusCreated {
		t.Fatal(c)
	}

	h.logs.Reset()
	if c := h.loginCode(evEmail, evPw); c != http.StatusOK {
		t.Fatalf("login = %d", c)
	}
	rec := h.one("auth.login", evPw, evEmail)
	is(t, rec, "info", "success", "")
	hasUser(t, rec, true)
	if _, leaked := rec["token_hash"]; leaked {
		t.Fatal("token_hash on a C1 event")
	}

	h.logs.Reset()
	h.loginCode("nobody@example.com", evPw)
	rec = h.one("auth.login", evPw, "nobody@example.com")
	is(t, rec, "warn", "denied", "unknown_email")
	hasUser(t, rec, false)

	h.logs.Reset()
	h.loginCode(evEmail, "wrong-password-1")
	rec = h.one("auth.login", "wrong-password-1", evEmail)
	is(t, rec, "warn", "denied", "bad_password")
	hasUser(t, rec, true)

	h.logs.Reset()
	h.users.failByEmail = errPG
	if c := h.loginCode(evEmail, evPw); c != http.StatusInternalServerError {
		t.Fatalf("pg down at lookup = %d", c)
	}
	is(t, h.one("auth.login", evPw, evEmail), "error", "failure", "pg_error")
	h.users.failByEmail = nil

	h.logs.Reset()
	h.history.failInsert = errPG
	if c := h.loginCode(evEmail, evPw); c != http.StatusInternalServerError {
		t.Fatalf("pg down at audit insert = %d", c)
	}
	rec = h.one("auth.login", evPw, evEmail)
	is(t, rec, "error", "failure", "pg_error")
	hasUser(t, rec, true)
	h.history.failInsert = nil
}

// Redis down at login: the audit row was written, the session wasn't. The
// row is revoked (audit.revoke success), or, if that fails too, the trail
// shows a session that never existed (partial).
func TestLoginSessionStoreDownEvents(t *testing.T) {
	h := newHarnessSessions(t, nil, failCreate)
	if c := h.register(evEmail, evPw); c != http.StatusCreated {
		t.Fatal(c)
	}

	h.logs.Reset()
	if c := h.loginCode(evEmail, evPw); c != http.StatusInternalServerError {
		t.Fatalf("login = %d", c)
	}
	is(t, h.one("auth.login", evPw), "error", "failure", "session_store_error")
	rec := h.one("audit.revoke", evPw)
	is(t, rec, "info", "success", "")
	hasUser(t, rec, true)

	h.logs.Reset()
	h.history.failRevoke = errPG
	h.loginCode(evEmail, evPw)
	is(t, h.one("auth.login", evPw), "error", "failure", "session_store_error")
	rec = h.one("audit.revoke", evPw)
	is(t, rec, "error", "partial", "orphan_compensation_failed")
	if th, _ := rec["token_hash"].(string); len(th) != 64 {
		t.Fatalf("partial audit.revoke without token_hash: %v", rec)
	}
}

type failingDelete struct {
	service.SessionStore
	err error
}

func (f failingDelete) Delete(context.Context, string) (bool, error) { return false, f.err }

func TestLogoutEvents(t *testing.T) {
	h := newHarness(t)
	tok := h.registerAndLogin(evEmail, evPw)

	h.logs.Reset()
	if w := h.do("POST", "/api/v1/auth/logout", tok, nil); w.Code != http.StatusNoContent {
		t.Fatalf("logout = %d", w.Code)
	}
	rec := h.one("auth.logout", tok)
	is(t, rec, "info", "success", "")
	hasUser(t, rec, true)
	is(t, h.one("audit.revoke", tok), "info", "success", "")
	if strings.Count(h.logs.String(), `"user_id"`) != strings.Count(h.logs.String(), "\n") {
		t.Fatalf("a line without user_id, or user_id twice:\n%s", h.logs)
	}

	// The session is gone but the audit row stays open: partial.
	tok = h.registerAndLogin("second@example.com", evPw)
	h.logs.Reset()
	h.history.failRevoke = errPG
	if w := h.do("POST", "/api/v1/auth/logout", tok, nil); w.Code != http.StatusNoContent {
		t.Fatalf("logout = %d", w.Code)
	}
	h.history.failRevoke = nil
	is(t, h.one("auth.logout", tok), "info", "success", "")
	rec = h.one("audit.revoke", tok)
	is(t, rec, "error", "partial", "pg_update_failed")
	if rec["token_hash"] != token.Hash(tok) {
		t.Fatalf("partial audit.revoke token_hash = %v", rec["token_hash"])
	}

	// No open audit row for the session.
	tok = h.registerAndLogin("third@example.com", evPw)
	for _, r := range h.history.rows {
		if r.rec.TokenHash == token.Hash(tok) {
			now := r.rec.ExpiresAt
			r.revokedAt = &now
		}
	}
	h.logs.Reset()
	h.do("POST", "/api/v1/auth/logout", tok, nil)
	is(t, h.one("audit.revoke", tok), "warn", "failure", "no_open_record")
}

func TestLogoutSessionStoreDownEvent(t *testing.T) {
	h := newHarnessSessions(t, nil, func(s service.SessionStore) service.SessionStore {
		return failingDelete{SessionStore: s, err: errors.New("redis: connection refused")}
	})
	tok := h.registerAndLogin(evEmail, evPw)

	h.logs.Reset()
	if w := h.do("POST", "/api/v1/auth/logout", tok, nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("logout = %d", w.Code)
	}
	rec := h.one("auth.logout", tok)
	is(t, rec, "error", "failure", "session_store_error")
	hasUser(t, rec, true)
	if n := len(h.events("audit.revoke")); n != 0 {
		t.Fatalf("%d audit.revoke events when the session wasn't deleted, want 0", n)
	}
}

// The guard's iam.authz events on iam-api's own routes (internal/iam/guard
// has the full set of cases).
func TestAuthzEvents(t *testing.T) {
	h := newHarness(t)
	valid, _ := token.Generate()
	for _, c := range []struct{ name, header, reason string }{
		{"no header", "", "missing_token"},
		{"not bearer", "Basic abc", "missing_token"},
		{"malformed", "Bearer not-a-token", "malformed_token"},
		{"unknown", "Bearer " + valid, "invalid_or_expired"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h.logs.Reset()
			req := httptest.NewRequest("GET", "/api/v1/users/profile", nil)
			if c.header != "" {
				req.Header.Set("Authorization", c.header)
			}
			h.srv.ServeHTTP(httptest.NewRecorder(), req)
			rec := h.one("iam.authz", valid, "not-a-token")
			is(t, rec, "warn", "denied", c.reason)
			hasUser(t, rec, false)
		})
	}

	tok := h.registerAndLogin(evEmail, evPw)
	h.logs.Reset()
	h.mr.SetError("connection refused")
	if w := h.do("GET", "/api/v1/users/profile", tok, nil); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("redis down = %d", w.Code)
	}
	is(t, h.one("iam.authz", tok), "error", "failure", "session_store_error")

	// A valid token isn't logged: the access log has the request.
	h.mr.SetError("")
	h.logs.Reset()
	h.do("GET", "/api/v1/users/profile", tok, nil)
	if n := len(h.events("iam.authz")); n != 0 {
		t.Fatalf("%d iam.authz events for a valid token, want 0", n)
	}
}

func TestProfileUpdateEvents(t *testing.T) {
	h := newHarness(t)
	tok := h.registerAndLogin(evEmail, evPw)
	put := func(body any) int { return h.do("PUT", "/api/v1/users/profile", tok, body).Code }

	h.logs.Reset()
	if c := put(map[string]string{"full_name": "Event User", "bio": "private bio text"}); c != http.StatusOK {
		t.Fatalf("update = %d", c)
	}
	rec := h.one("user.profile_update", tok, "Event User", "private bio text")
	is(t, rec, "info", "success", "")
	hasUser(t, rec, true)

	h.logs.Reset()
	put(map[string]string{})
	is(t, h.one("user.profile_update"), "warn", "denied", "invalid_input")

	h.logs.Reset()
	h.users.failUpdate = errPG
	if c := put(map[string]string{"bio": "x"}); c != http.StatusInternalServerError {
		t.Fatalf("pg down = %d", c)
	}
	is(t, h.one("user.profile_update"), "error", "failure", "pg_error")
	h.users.failUpdate = nil

	h.logs.Reset()
	h.users.mu.Lock()
	h.users.byID = map[string]*repository.User{}
	h.users.mu.Unlock()
	if c := put(map[string]string{"bio": "x"}); c != http.StatusNotFound {
		t.Fatalf("deleted user = %d", c)
	}
	is(t, h.one("user.profile_update"), "warn", "denied", "not_found")
}

func TestPanicEvent(t *testing.T) {
	var buf strings.Builder
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(api.RequestContext(logger.New(&buf, slog.LevelDebug, "iam-api")), api.Recovery())
	r.GET("/boom", func(*gin.Context) { panic("boom") })
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/boom", nil))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d", w.Code)
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(buf.String())), &rec); err != nil {
		t.Fatalf("%v: %s", err, buf.String())
	}
	if rec["event"] != "app.panic" || rec["outcome"] != "failure" || rec["level"] != "error" {
		t.Fatalf("panic logged as %v", rec)
	}
}
