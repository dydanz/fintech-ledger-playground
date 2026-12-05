package api_test

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"testing"
	"time"

	"fintech-ledger-playground/internal/iam/audit"
	"fintech-ledger-playground/internal/service"
	"fintech-ledger-playground/internal/session"
	"fintech-ledger-playground/internal/token"
)

// M1.5 (spec/2026-12-05 TRD - IAM §5.2, §5.3): 6 h sessions with an idle
// key, lockout at the 5th failed login, disabled users, and an audit row for
// every login, failed login, lockout, logout, registration and password
// change.

type failingCreate struct{ service.SessionStore }

func (failingCreate) Create(context.Context, string, string, time.Duration) error {
	return errors.New("redis: connection refused")
}

var requestIDField = regexp.MustCompile(`"request_id":"[^"]*"`)

// withoutRequestID drops the one field two error answers always differ in.
func withoutRequestID(body string) string { return requestIDField.ReplaceAllString(body, "") }

// failCreate makes AuthService's session writes fail (the Auth middleware
// still reads the real store).
func failCreate(s service.SessionStore) service.SessionStore { return failingCreate{s} }

func TestLoginExpiresIn6h(t *testing.T) {
	h := newHarness(t)
	tok := h.registerAndLogin("six@example.com", evPw) // checks expires_in 21600
	hash := token.Hash(tok)
	if ttl := h.mr.TTL(session.KeyPrefix + hash); ttl != 6*time.Hour {
		t.Fatalf("session TTL = %v, want 6h", ttl)
	}
	if ttl := h.mr.TTL(session.IdlePrefix + hash); ttl != 30*time.Minute {
		t.Fatalf("idle TTL = %v, want 30m", ttl)
	}
	if service.TokenTTL != 6*time.Hour {
		t.Fatalf("TokenTTL = %v", service.TokenTTL)
	}
}

// Five wrong passwords lock the account for 15 minutes: the right password
// then gets the same 401 as a wrong one. Each failure and the lock are
// audited; a locked attempt is only logged.
func TestLockoutAfterFiveFailures(t *testing.T) {
	h := newHarness(t)
	if c := h.register(evEmail, evPw); c != http.StatusCreated {
		t.Fatal(c)
	}
	wrong, _ := h.login(evEmail, "wrong-password-1")
	for range session.LockoutFailures - 1 {
		h.login(evEmail, "wrong-password-1")
	}
	h.logs.Reset()
	locked, _ := h.login(evEmail, evPw)
	if locked.code != http.StatusUnauthorized || withoutRequestID(locked.body) != withoutRequestID(wrong.body) {
		t.Fatalf("locked login = %d %s, want the wrong-password answer %d %s", locked.code, locked.body, wrong.code, wrong.body)
	}
	rec := h.one("auth.login", evPw, evEmail)
	is(t, rec, "warn", "denied", "locked")
	hasUser(t, rec, true)

	want := []string{"user.registered", "auth.login_failed", "auth.login_failed", "auth.login_failed", "auth.login_failed",
		"auth.login_failed", "auth.locked"}
	if got := h.audit.actions(); !slices.Equal(got, want) {
		t.Fatalf("audit actions = %v, want %v", got, want)
	}
	for i, e := range h.audit.events[1:6] {
		if e.ActorKind != audit.ActorAnonymous || e.TargetType != "user" || e.After["failures"] != i+1 || e.After["reason"] != "bad_password" {
			t.Fatalf("failure %d audit event = %+v", i+1, e)
		}
		if e.ActorIP == "" || e.UserAgent != "api-test/1.0" || e.RequestID == "" {
			t.Fatalf("failure %d without request metadata: %+v", i+1, e)
		}
	}

	h.mr.FastForward(session.LockoutWindow + time.Second)
	if c := h.loginCode(evEmail, evPw); c != http.StatusOK {
		t.Fatalf("login 15 min later = %d", c)
	}
	if h.mr.Exists(session.LockoutPrefix + h.audit.events[0].TargetID) {
		t.Fatal("a successful login left the failure counter")
	}
}

func TestSuccessfulLoginResetsTheFailureCount(t *testing.T) {
	h := newHarness(t)
	h.register(evEmail, evPw)
	for range session.LockoutFailures - 1 {
		h.login(evEmail, "wrong-password-1")
	}
	if c := h.loginCode(evEmail, evPw); c != http.StatusOK {
		t.Fatalf("login = %d", c)
	}
	for range session.LockoutFailures - 1 {
		h.login(evEmail, "wrong-password-1")
	}
	if c := h.loginCode(evEmail, evPw); c != http.StatusOK {
		t.Fatalf("login after 4+4 failures with a success between = %d (locked?)", c)
	}
}

// An unknown email has no user to count against or audit: it's only logged.
func TestUnknownEmailIsNotAudited(t *testing.T) {
	h := newHarness(t)
	for range session.LockoutFailures + 1 {
		h.login("nobody@example.com", evPw)
	}
	if n := len(h.audit.events); n != 0 {
		t.Fatalf("%d audit events for an unknown email: %v", n, h.audit.actions())
	}
}

func TestDisabledUserSameErrorAsWrongPassword(t *testing.T) {
	h := newHarness(t)
	h.register(evEmail, evPw)
	wrong, _ := h.login(evEmail, "wrong-password-1")
	for _, u := range h.users.byID {
		u.Status = "disabled"
	}
	h.logs.Reset()
	got, _ := h.login(evEmail, evPw)
	if got.code != wrong.code || withoutRequestID(got.body) != withoutRequestID(wrong.body) {
		t.Fatalf("disabled login = %d %s, want %d %s", got.code, got.body, wrong.code, wrong.body)
	}
	rec := h.one("auth.login", evPw, evEmail)
	is(t, rec, "warn", "denied", "disabled")
	hasUser(t, rec, true)
	last := h.audit.events[len(h.audit.events)-1]
	if last.Action != "auth.login_failed" || last.After["reason"] != "disabled" {
		t.Fatalf("last audit event = %+v", last)
	}
	if n, _ := h.mr.Get(session.LockoutPrefix + last.TargetID); n != "1" {
		t.Fatalf("failure count = %q after one wrong password and the right one on a disabled account, want 1", n)
	}
}

// If the failure count can't be read or written, logins are refused (503):
// lockout must not silently switch off.
func TestLockoutStoreDownFailsClosed(t *testing.T) {
	h := newHarness(t)
	h.register(evEmail, evPw)
	h.mr.SetError("connection refused")
	h.logs.Reset()
	if c := h.loginCode(evEmail, evPw); c != http.StatusServiceUnavailable {
		t.Fatalf("login with Redis down = %d, want 503", c)
	}
	is(t, h.one("auth.login", evPw, evEmail), "error", "failure", "session_store_error")
	if len(h.history.rows) != 0 {
		t.Fatal("a history row was written though the lockout check failed")
	}
}

// A failed login that can't be audited is refused with 500, like any other
// audit failure.
func TestFailedLoginAuditDownIs500(t *testing.T) {
	h := newHarness(t)
	h.register(evEmail, evPw)
	h.audit.failAppend = errPG
	h.logs.Reset()
	if c := h.loginCode(evEmail, "wrong-password-1"); c != http.StatusInternalServerError {
		t.Fatalf("login = %d, want 500", c)
	}
	is(t, h.one("auth.login", "wrong-password-1", evEmail), "error", "failure", "pg_error")
}

// Each security event's audit row names the actor, target and request.
func TestAuthAuditEvents(t *testing.T) {
	h := newHarness(t)
	tok := h.registerAndLogin(evEmail, evPw)
	if r := h.changePassword(tok, evPw, "a-new-password-2"); r.code != http.StatusNoContent {
		t.Fatalf("password change = %d %s", r.code, r.body)
	}
	tok2 := h.registerAndLogin("second@example.com", evPw)
	if w := h.do("POST", "/api/v1/auth/logout", tok2, nil); w.Code != http.StatusNoContent {
		t.Fatalf("logout = %d", w.Code)
	}

	want := []string{"user.registered", "auth.login", "user.password_changed", "user.registered", "auth.login", "auth.logout"}
	if got := h.audit.actions(); !slices.Equal(got, want) {
		t.Fatalf("audit actions = %v, want %v", got, want)
	}
	first, second := h.audit.events[0].TargetID, h.audit.events[3].TargetID
	if first == second {
		t.Fatal("both users have the same id")
	}
	for i, e := range h.audit.events {
		uid := first
		if i >= 3 {
			uid = second
		}
		if e.ActorKind != audit.ActorUser || e.ActorUserID == nil || *e.ActorUserID != uid || e.TargetType != "user" || e.TargetID != uid {
			t.Fatalf("%s: actor %s %v, target %s %s; want user %s", e.Action, e.ActorKind, e.ActorUserID, e.TargetType, e.TargetID, uid)
		}
		if e.ActorIP == "" || e.UserAgent != "api-test/1.0" || e.RequestID == "" {
			t.Fatalf("%s without request metadata: %+v", e.Action, e)
		}
	}
	if got := h.audit.groups[first]; !slices.Equal(got, []string{"customers"}) {
		t.Fatalf("groups joined at registration = %v", got)
	}
}

type failingReset struct{ service.Lockout }

func (failingReset) Reset(context.Context, string) error { return errors.New("redis: i/o timeout") }

// A count that can't be cleared doesn't undo a good login: it's a warning,
// and the old failures expire on their own.
func TestLockoutResetFailureKeepsTheLogin(t *testing.T) {
	h := newHarnessFull(t, nil, nil, func(l service.Lockout) service.Lockout { return failingReset{l} })
	h.register(evEmail, evPw)
	h.logs.Reset()
	if c := h.loginCode(evEmail, evPw); c != http.StatusOK {
		t.Fatalf("login = %d", c)
	}
	is(t, h.one("auth.login", evPw, evEmail), "info", "success", "")
	rec := h.one("dependency.call", evPw, evEmail)
	is(t, rec, "warn", "failure", "unknown")
	if rec["dependency"] != "redis" || rec["operation"] != "lockout_reset" {
		t.Fatalf("dependency.call = %v", rec)
	}
	hasUser(t, rec, true)
}

// M2.1: login builds the user's access set (iam:access:<id>) after the
// history and audit rows commit and before the session exists, for the
// session's TTL.
func TestLoginBuildsAccessBeforeSession(t *testing.T) {
	h := newHarness(t)
	h.registerAndLogin(evEmail, evPw)
	if len(h.access.calls) != 1 {
		t.Fatalf("access builds = %d, want 1", len(h.access.calls))
	}
	c := h.access.calls[0]
	if c.userID != h.audit.events[0].TargetID || c.ttl != service.TokenTTL || c.sessionExisted {
		t.Fatalf("build = %+v, want the user, TTL %v, before the session", c, service.TokenTTL)
	}
	// Failed logins build nothing.
	h.login(evEmail, "wrong-password-1")
	if len(h.access.calls) != 1 {
		t.Fatalf("a failed login built the access set")
	}
}

// If the set can't be built, no session is created: the history row is
// revoked, as for a session failure, and the login answers 500.
func TestLoginAccessBuildFailure(t *testing.T) {
	h := newHarness(t)
	h.register(evEmail, evPw)
	h.access.err = errors.New("redis: connection refused")
	h.logs.Reset()
	if c := h.loginCode(evEmail, evPw); c != http.StatusInternalServerError {
		t.Fatalf("login = %d, want 500", c)
	}
	rec := h.one("auth.login", evPw, evEmail)
	is(t, rec, "error", "failure", "access_error")
	hasUser(t, rec, true)
	is(t, h.one("audit.revoke", evPw), "info", "success", "")
	if len(h.history.rows) != 1 || h.history.rows[0].revokedAt == nil {
		t.Fatal("history row not revoked")
	}
	if keys := h.mr.Keys(); slices.ContainsFunc(keys, func(k string) bool {
		return len(k) > len(session.KeyPrefix) && k[:len(session.KeyPrefix)] == session.KeyPrefix
	}) {
		t.Fatalf("a session was created: %v", keys)
	}
}
