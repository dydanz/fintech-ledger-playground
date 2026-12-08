package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"fintech-ledger-playground/internal/api"
	"fintech-ledger-playground/internal/session"
)

// IAM phase H, Task H3: failed logins per client address.

const ipLimitPw = "right-password-1"

// withIPLimit turns the limit on: failures in window, counted in the
// harness's miniredis.
func withIPLimit(h *harness, failures int, window time.Duration) {
	h.auth.SetIPLimiter(session.NewIPLimit(h.rdb, failures, window))
}

// loginFrom logs in from RemoteAddr addr, with extra headers.
func (h *harness) loginFrom(addr, email, pw string, hdr map[string]string) *httptest.ResponseRecorder {
	h.t.Helper()
	b, _ := json.Marshal(map[string]string{"email": email, "password": pw})
	req := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(b))
	req.RemoteAddr = addr
	req.Header.Set("Content-Type", "application/json")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.srv.ServeHTTP(w, req)
	return w
}

// Review Focus 1: one address tries many accounts, one bad password each;
// at the limit even the right password for another account is refused,
// before the user lookup (no auth.login_failed audit row, no lockout count).
func TestLoginIPLimitStopsSpraying(t *testing.T) {
	h := newHarness(t)
	withIPLimit(h, 3, 10*time.Minute)
	if c := h.register("target@example.com", ipLimitPw); c != http.StatusCreated {
		t.Fatalf("register: %d", c)
	}
	for i := 0; i < 3; i++ {
		if w := h.loginFrom("198.51.100.9:5000", fmt.Sprintf("victim%d@example.com", i), "guess-password", nil); w.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: %d %s", i, w.Code, w.Body)
		}
	}
	h.logs.Reset()
	audits := h.audit.count()
	w := h.loginFrom("198.51.100.9:5001", "target@example.com", ipLimitPw, nil)
	if w.Code != http.StatusTooManyRequests || errorCode(t, w.Body.Bytes()) != "too_many_attempts" {
		t.Fatalf("at the limit: %d %s", w.Code, w.Body)
	}
	retry, err := strconv.Atoi(w.Header().Get("Retry-After"))
	if err != nil || retry < 590 || retry > 600 {
		t.Fatalf("Retry-After = %q, want about 600", w.Header().Get("Retry-After"))
	}
	rec := h.one("auth.login", ipLimitPw, "target@example.com")
	is(t, rec, "warn", "denied", "ip_limited")
	hasUser(t, rec, false)
	if rec["failures"] != float64(3) {
		t.Fatalf("failures = %v, want 3", rec["failures"])
	}
	if n := h.audit.count(); n != audits {
		t.Fatalf("%d audit rows written for a limited address", n-audits)
	}
	// Another address is unaffected.
	if w := h.loginFrom("198.51.100.10:5000", "target@example.com", ipLimitPw, nil); w.Code != http.StatusOK {
		t.Fatalf("other address: %d %s", w.Code, w.Body)
	}
}

// Every kind of failure counts: unknown email, wrong password, locked,
// disabled.
func TestLoginIPLimitCountsEveryFailure(t *testing.T) {
	h := newHarness(t)
	withIPLimit(h, 100, 10*time.Minute)
	if c := h.register("u@example.com", ipLimitPw); c != http.StatusCreated {
		t.Fatalf("register: %d", c)
	}
	const addr = "198.51.100.20:5000"
	h.loginFrom(addr, "nobody@example.com", ipLimitPw, nil) // unknown_email
	for i := 0; i < 6; i++ {                                // 5 bad_password, then locked
		h.loginFrom(addr, "u@example.com", "wrong-password", nil)
	}
	if got, _ := h.mr.Get(session.IPLimitPrefix + "198.51.100.20"); got != "7" {
		t.Fatalf("counter = %q, want 7", got)
	}
}

// Review Focus 3: successful logins never count.
func TestLoginIPLimitIgnoresSuccess(t *testing.T) {
	h := newHarness(t)
	withIPLimit(h, 3, 10*time.Minute)
	if c := h.register("ok@example.com", ipLimitPw); c != http.StatusCreated {
		t.Fatalf("register: %d", c)
	}
	for i := 0; i < 20; i++ {
		if w := h.loginFrom("198.51.100.30:5000", "ok@example.com", ipLimitPw, nil); w.Code != http.StatusOK {
			t.Fatalf("login %d: %d %s", i, w.Code, w.Body)
		}
	}
	if h.mr.Exists(session.IPLimitPrefix + "198.51.100.30") {
		t.Fatal("a successful login was counted")
	}
}

// Review Focus 2: behind ledger-console, the address counted is the one the
// console vouches for; with a wrong console token, the peer's.
func TestLoginIPLimitUsesConsoleClientIP(t *testing.T) {
	h := newHarnessWith(t, withConsoleToken)
	withIPLimit(h, 2, 10*time.Minute)
	const console = "10.9.0.2:41000"
	spray := map[string]string{api.HeaderConsoleToken: consoleToken, api.HeaderConsoleClientIP: "203.0.113.66"}
	for i := 0; i < 2; i++ {
		h.loginFrom(console, "nobody@example.com", "guess-password", spray)
	}
	if w := h.loginFrom(console, "nobody@example.com", "guess-password", spray); w.Code != http.StatusTooManyRequests {
		t.Fatalf("spraying client: %d %s", w.Code, w.Body)
	}
	other := map[string]string{api.HeaderConsoleToken: consoleToken, api.HeaderConsoleClientIP: "203.0.113.67"}
	if w := h.loginFrom(console, "nobody@example.com", "guess-password", other); w.Code != http.StatusUnauthorized {
		t.Fatalf("other client behind the console: %d %s", w.Code, w.Body)
	}
	if h.mr.Exists(session.IPLimitPrefix + "10.9.0.2") {
		t.Fatal("the console's own address was counted")
	}
	// A claimed address without the right token counts against the peer.
	forged := map[string]string{api.HeaderConsoleToken: "guess", api.HeaderConsoleClientIP: "203.0.113.68"}
	h.loginFrom("192.0.2.5:6000", "nobody@example.com", "guess-password", forged)
	if !h.mr.Exists(session.IPLimitPrefix+"192.0.2.5") || h.mr.Exists(session.IPLimitPrefix+"203.0.113.68") {
		t.Fatalf("forged header: keys %v", h.mr.Keys())
	}
}

// Review Focus 4: Redis unreachable fails the login closed.
func TestLoginIPLimitFailsClosed(t *testing.T) {
	h := newHarness(t)
	if c := h.register("u@example.com", ipLimitPw); c != http.StatusCreated {
		t.Fatalf("register: %d", c)
	}
	dead := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialTimeout: 100 * time.Millisecond})
	t.Cleanup(func() { dead.Close() })
	h.auth.SetIPLimiter(session.NewIPLimit(dead, 3, 10*time.Minute))
	h.logs.Reset()
	w := h.loginFrom("198.51.100.40:5000", "u@example.com", ipLimitPw, nil)
	if w.Code != http.StatusServiceUnavailable || errorCode(t, w.Body.Bytes()) != "session_store_unavailable" {
		t.Fatalf("redis down: %d %s", w.Code, w.Body)
	}
	is(t, h.one("auth.login", ipLimitPw), "error", "failure", "session_store_error")
	if len(h.history.rows) != 0 {
		t.Fatal("a session was issued with the limit unreadable")
	}
}

// The window ends: the address may log in again.
func TestLoginIPLimitWindowEnds(t *testing.T) {
	h := newHarness(t)
	withIPLimit(h, 2, time.Minute)
	if c := h.register("u@example.com", ipLimitPw); c != http.StatusCreated {
		t.Fatalf("register: %d", c)
	}
	const addr = "198.51.100.50:5000"
	h.loginFrom(addr, "nobody@example.com", "guess-password", nil)
	h.loginFrom(addr, "nobody@example.com", "guess-password", nil)
	if w := h.loginFrom(addr, "u@example.com", ipLimitPw, nil); w.Code != http.StatusTooManyRequests {
		t.Fatalf("limited: %d", w.Code)
	}
	h.mr.FastForward(time.Minute + time.Second)
	if w := h.loginFrom(addr, "u@example.com", ipLimitPw, nil); w.Code != http.StatusOK {
		t.Fatalf("after the window: %d %s", w.Code, w.Body)
	}
}

func (f *fakeRecorder) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.events)
}
