package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"

	"fintech-ledger-playground/internal/api"
	"fintech-ledger-playground/internal/iam/access"
	"fintech-ledger-playground/internal/iam/audit"
	"fintech-ledger-playground/internal/iam/guard"
	"fintech-ledger-playground/internal/iam/guard/guardtest"
	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/repository"
	"fintech-ledger-playground/internal/service"
	"fintech-ledger-playground/internal/session"
	"fintech-ledger-playground/internal/token"
)

// --- in-memory fakes for the PostgreSQL repositories ---

type fakeUsers struct {
	mu          sync.Mutex
	byID        map[string]*repository.User
	seq         int
	failPwWrite error // UpdatePasswordHash returns it when set
	failCreate  error // Create returns it when set
	failByEmail error // GetByEmail returns it when set
	failUpdate  error // UpdateProfile returns it when set
}

func (f *fakeUsers) Create(_ context.Context, email, hash string) (repository.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failCreate != nil {
		return repository.User{}, f.failCreate
	}
	for _, u := range f.byID {
		if strings.EqualFold(u.Email, email) {
			return repository.User{}, repository.ErrEmailTaken
		}
	}
	f.seq++
	now := time.Now()
	u := &repository.User{ID: fmt.Sprintf("00000000-0000-4000-8000-%012d", f.seq), Email: email, PasswordHash: hash,
		Groups: []string{}, Status: "active", CreatedAt: now, UpdatedAt: now}
	f.byID[u.ID] = u
	return *u, nil
}

// setGroups replaces the user's groups, as the repository reads them from
// iam.user_groups.
func (f *fakeUsers) setGroups(id string, groups ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.byID[id].Groups = groups
}

func (f *fakeUsers) GetByEmail(_ context.Context, email string) (repository.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failByEmail != nil {
		return repository.User{}, f.failByEmail
	}
	for _, u := range f.byID {
		if strings.EqualFold(u.Email, email) {
			return *u, nil
		}
	}
	return repository.User{}, repository.ErrNotFound
}

func (f *fakeUsers) GetByID(_ context.Context, id string) (repository.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u, ok := f.byID[id]; ok {
		return *u, nil
	}
	return repository.User{}, repository.ErrNotFound
}

func (f *fakeUsers) UpdateProfile(_ context.Context, id string, p repository.ProfileUpdate) (repository.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failUpdate != nil {
		return repository.User{}, f.failUpdate
	}
	u, ok := f.byID[id]
	if !ok {
		return repository.User{}, repository.ErrNotFound
	}
	if p.FullName != nil {
		u.FullName = *p.FullName
	}
	if p.Bio != nil {
		u.Bio = *p.Bio
	}
	u.UpdatedAt = time.Now()
	return *u, nil
}

func (f *fakeUsers) UpdatePasswordHash(_ context.Context, id, hash string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failPwWrite != nil {
		return f.failPwWrite
	}
	u, ok := f.byID[id]
	if !ok {
		return repository.ErrNotFound
	}
	u.PasswordHash = hash
	u.UpdatedAt = time.Now()
	return nil
}

type historyRow struct {
	rec       repository.TokenRecord
	revokedAt *time.Time
}

type fakeHistory struct {
	mu            sync.Mutex
	rows          []*historyRow
	failRevokeAll error // RevokeAllForUser returns it when set
	failInsert    error // Insert returns it when set
	failRevoke    error // Revoke returns it when set
}

func (f *fakeHistory) Insert(_ context.Context, rec repository.TokenRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failInsert != nil {
		return f.failInsert
	}
	f.rows = append(f.rows, &historyRow{rec: rec})
	return nil
}

func (f *fakeHistory) Revoke(_ context.Context, hash string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failRevoke != nil {
		return false, f.failRevoke
	}
	for _, r := range f.rows {
		if r.rec.TokenHash == hash && r.revokedAt == nil {
			now := time.Now()
			r.revokedAt = &now
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeHistory) RevokeAllForUser(_ context.Context, userID string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failRevokeAll != nil {
		return 0, f.failRevokeAll
	}
	var n int64
	for _, r := range f.rows {
		if r.rec.UserID == userID && r.revokedAt == nil && r.rec.ExpiresAt.After(time.Now()) {
			now := time.Now()
			r.revokedAt = &now
			n++
		}
	}
	return n, nil
}

// fakeRecorder stands in for iam/store's transactions (service.Recorder):
// the change goes to the fakes above and its audit event is kept, if both
// succeed. Every event must pass audit.Event.Validate, as the real writer
// requires.
type fakeRecorder struct {
	t          *testing.T
	mu         sync.Mutex
	users      *fakeUsers
	history    *fakeHistory
	events     []audit.Event
	groups     map[string][]string // user id -> groups joined at registration
	failAppend error               // every write fails with it when set
}

func (f *fakeRecorder) add(e audit.Event) error {
	if err := e.Validate(); err != nil {
		f.t.Errorf("invalid audit event %+v: %v", e, err)
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, e)
	return nil
}

func (f *fakeRecorder) Register(ctx context.Context, email, hash string, e audit.Event) (repository.User, error) {
	if f.failAppend != nil {
		return repository.User{}, f.failAppend
	}
	u, err := f.users.Create(ctx, email, hash)
	if err != nil {
		return u, err
	}
	e.ActorKind, e.ActorUserID, e.TargetID = audit.ActorUser, &u.ID, u.ID
	f.mu.Lock()
	f.groups[u.ID] = []string{"customers"}
	f.mu.Unlock()
	f.users.setGroups(u.ID, "customers")
	u.Groups = []string{"customers"}
	return u, f.add(e)
}

func (f *fakeRecorder) Login(ctx context.Context, rec repository.TokenRecord, e audit.Event) error {
	if f.failAppend != nil {
		return f.failAppend
	}
	if err := f.history.Insert(ctx, rec); err != nil {
		return err
	}
	return f.add(e)
}

func (f *fakeRecorder) Logout(ctx context.Context, tokenHash string, e audit.Event) (bool, error) {
	if f.failAppend != nil {
		return false, f.failAppend
	}
	ok, err := f.history.Revoke(ctx, tokenHash)
	if err != nil {
		return false, err
	}
	return ok, f.add(e)
}

func (f *fakeRecorder) SetPassword(ctx context.Context, userID, hash string, e audit.Event) error {
	if f.failAppend != nil {
		return f.failAppend
	}
	if err := f.users.UpdatePasswordHash(ctx, userID, hash); err != nil {
		return err
	}
	return f.add(e)
}

func (f *fakeRecorder) Append(_ context.Context, e audit.Event) error {
	if f.failAppend != nil {
		return f.failAppend
	}
	return f.add(e)
}

// actions lists the recorded audit actions in order.
func (f *fakeRecorder) actions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, e := range f.events {
		out = append(out, e.Action)
	}
	return out
}

// fakeAccess stands in for access.LoginBuilder.BuildAtLogin: it records each
// call and whether the user's session already existed at that moment, and
// stores a customer's access set, as a registered user's would be.
type fakeAccess struct {
	mu    sync.Mutex
	mr    *miniredis.Miniredis
	rdb   *redis.Client
	calls []accessCall
	err   error
}

type accessCall struct {
	userID         string
	ttl            time.Duration
	sessionExisted bool
}

func (f *fakeAccess) BuildAtLogin(_ context.Context, userID string, ttl time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, accessCall{userID: userID, ttl: ttl, sessionExisted: f.mr.Exists(session.UserIndexPrefix + userID)})
	if f.err != nil {
		return f.err
	}
	return access.New(f.rdb).Replace(context.Background(), userID, guardtest.Codes("customer"), ttl)
}

// --- harness ---

type harness struct {
	t       *testing.T
	srv     http.Handler
	mr      *miniredis.Miniredis
	users   *fakeUsers
	history *fakeHistory
	audit   *fakeRecorder
	access  *fakeAccess
	logs    *bytes.Buffer
	rdb     *redis.Client // the harness's miniredis, as the guard reads it
	auth    *service.AuthService
}

func newHarness(t *testing.T) *harness { return newHarnessWith(t, nil) }

// newHarnessWith lets a test adjust the router's Deps.
func newHarnessWith(t *testing.T, adjust func(*api.Deps)) *harness {
	t.Helper()
	return newHarnessSessions(t, adjust, nil)
}

// newHarnessSessions also lets a test wrap the session store AuthService
// writes to (the Auth middleware still reads the real one).
func newHarnessSessions(t *testing.T, adjust func(*api.Deps), wrap func(service.SessionStore) service.SessionStore) *harness {
	t.Helper()
	return newHarnessFull(t, adjust, wrap, nil)
}

// newHarnessFull also lets a test wrap the lockout counter.
func newHarnessFull(t *testing.T, adjust func(*api.Deps), wrap func(service.SessionStore) service.SessionStore,
	wrapLockout func(service.Lockout) service.Lockout) *harness {
	t.Helper()
	gin.SetMode(gin.TestMode)

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { rdb.Close() })

	users := &fakeUsers{byID: map[string]*repository.User{}}
	history := &fakeHistory{}
	sessions := session.NewRedisStore(rdb)

	var authSessions service.SessionStore = sessions
	if wrap != nil {
		authSessions = wrap(sessions)
	}
	rec := &fakeRecorder{t: t, users: users, history: history, groups: map[string][]string{}}
	var lockout service.Lockout = session.NewLockout(rdb)
	if wrapLockout != nil {
		lockout = wrapLockout(lockout)
	}
	acc := &fakeAccess{mr: mr, rdb: rdb}
	authSvc, err := service.NewAuthService(users, history, authSessions, lockout, rec, acc, bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}

	logs := &bytes.Buffer{}
	deps := api.Deps{
		Logger: logger.New(logs, slog.LevelDebug, "iam-api"),
		Auth:   authSvc,
		Users:  service.NewUserService(users),
		Guard:  guard.New(rdb),
		Ready:  func(context.Context) error { return nil },
		IAM:    api.IAMDeps{Admin: &fakeIAMAdmin{}, Reader: &fakeIAMReader{}, Sessions: sessions},
	}
	if adjust != nil {
		adjust(&deps)
	}
	r, err := api.NewRouter(deps)
	if err != nil {
		t.Fatal(err)
	}
	return &harness{t: t, srv: r, mr: mr, users: users, history: history, audit: rec, access: acc, logs: logs, rdb: rdb, auth: authSvc}
}

func (h *harness) do(method, path, bearer string, body any) *httptest.ResponseRecorder {
	h.t.Helper()
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rdr)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "api-test/1.0")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := httptest.NewRecorder()
	h.srv.ServeHTTP(w, req)
	return w
}

func (h *harness) registerAndLogin(email, pw string) string {
	h.t.Helper()
	if w := h.do("POST", "/api/v1/auth/register", "", map[string]string{"email": email, "password": pw}); w.Code != http.StatusCreated {
		h.t.Fatalf("register: %d %s", w.Code, w.Body)
	}
	w := h.do("POST", "/api/v1/auth/login", "", map[string]string{"email": email, "password": pw})
	if w.Code != http.StatusOK {
		h.t.Fatalf("login: %d %s", w.Code, w.Body)
	}
	var res struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		TokenType   string `json:"token_type"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		h.t.Fatal(err)
	}
	if res.ExpiresIn != 21600 || res.TokenType != "Bearer" || !token.WellFormed(res.AccessToken) {
		h.t.Fatalf("unexpected login response: %+v", res)
	}
	return res.AccessToken
}

// --- tests ---

func TestFullFlow(t *testing.T) {
	h := newHarness(t)
	tok := h.registerAndLogin("Alice@Example.com", "correct horse battery")

	// Redis holds the session under the hashed key with a 6h TTL.
	key := session.KeyPrefix + token.Hash(tok)
	if !h.mr.Exists(key) {
		t.Fatalf("expected redis key %s", key)
	}
	if ttl := h.mr.TTL(key); ttl != 6*time.Hour {
		t.Fatalf("ttl = %v, want 6h", ttl)
	}
	if h.mr.Exists(session.KeyPrefix + tok) {
		t.Fatal("raw token must not be used as a redis key")
	}

	// Audit trail stores only the hash plus request metadata.
	if len(h.history.rows) != 1 {
		t.Fatalf("history rows = %d", len(h.history.rows))
	}
	rec := h.history.rows[0].rec
	if rec.TokenHash != token.Hash(tok) || rec.UserAgent != "api-test/1.0" || !rec.LoginIP.IsValid() {
		t.Fatalf("bad audit record: %+v", rec)
	}

	// Profile update on a protected route.
	w := h.do("PUT", "/api/v1/users/profile", tok, map[string]string{"full_name": "  Alice Liddell ", "bio": "Down the rabbit hole"})
	if w.Code != http.StatusOK {
		t.Fatalf("update profile: %d %s", w.Code, w.Body)
	}
	var prof map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &prof)
	if prof["full_name"] != "Alice Liddell" || prof["email"] != "alice@example.com" {
		t.Fatalf("profile = %v", prof)
	}
	if _, leaked := prof["password_hash"]; leaked {
		t.Fatal("password hash leaked")
	}

	// Logout kills the Redis session and stamps the audit record.
	if w := h.do("POST", "/api/v1/auth/logout", tok, nil); w.Code != http.StatusNoContent {
		t.Fatalf("logout: %d %s", w.Code, w.Body)
	}
	if h.mr.Exists(key) {
		t.Fatal("session key survived logout")
	}
	if h.history.rows[0].revokedAt == nil {
		t.Fatal("audit record not revoked")
	}

	// Token no longer works.
	if w := h.do("PUT", "/api/v1/users/profile", tok, map[string]string{"bio": "x"}); w.Code != http.StatusUnauthorized {
		t.Fatalf("after logout: %d", w.Code)
	}
}

func TestTokenExpiresAfterSixHours(t *testing.T) {
	h := newHarness(t)
	tok := h.registerAndLogin("bob@example.com", "password123")

	// A request every 25 min keeps the idle key alive; the session still
	// ends 6 h after login (absolute, TRD §5.2).
	for elapsed := time.Duration(0); elapsed < 6*time.Hour-25*time.Minute; elapsed += 25 * time.Minute {
		h.mr.FastForward(25 * time.Minute)
		if w := h.do("GET", "/api/v1/users/profile", tok, nil); w.Code != http.StatusOK {
			t.Fatalf("before expiry, %v after login: %d", elapsed+25*time.Minute, w.Code)
		}
	}
	h.mr.FastForward(6*time.Hour - 14*25*time.Minute - time.Minute) // 1 min before expiry
	if w := h.do("GET", "/api/v1/users/profile", tok, nil); w.Code != http.StatusOK {
		t.Fatalf("1 min before expiry: %d", w.Code)
	}
	h.mr.FastForward(2 * time.Minute)
	if w := h.do("GET", "/api/v1/users/profile", tok, nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("after expiry: %d", w.Code)
	}
}

func TestSessionWithoutTTLIsRejected(t *testing.T) {
	h := newHarness(t)
	tok := h.registerAndLogin("carol@example.com", "password123")
	key := session.KeyPrefix + token.Hash(tok)
	val, _ := h.mr.Get(key)
	_ = h.mr.Set(key, val) // re-set without TTL
	if h.mr.TTL(key) != 0 {
		t.Fatal("expected key without TTL")
	}

	if w := h.do("GET", "/api/v1/users/profile", tok, nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("persisted key accepted: %d", w.Code)
	}
}

func TestAuthMiddlewareRejections(t *testing.T) {
	h := newHarness(t)
	valid, _ := token.Generate()

	cases := map[string]string{
		"missing":   "",
		"wrong":     "Basic abc",
		"malformed": "Bearer not-a-token",
		"unknown":   "Bearer " + valid,
	}
	for name, header := range cases {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/api/v1/auth/logout", nil)
			if header != "" {
				req.Header.Set("Authorization", header)
			}
			w := httptest.NewRecorder()
			h.srv.ServeHTTP(w, req)
			if w.Code != http.StatusUnauthorized {
				t.Fatalf("code = %d", w.Code)
			}
			if w.Header().Get("WWW-Authenticate") == "" {
				t.Fatal("missing WWW-Authenticate")
			}
		})
	}
}

func TestRedisDownReturns503(t *testing.T) {
	h := newHarness(t)
	tok := h.registerAndLogin("dave@example.com", "password123")
	h.mr.SetError("connection refused")

	if w := h.do("GET", "/api/v1/users/profile", tok, nil); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("code = %d", w.Code)
	}
}

func TestLoginFailedRedisRevokesAuditRow(t *testing.T) {
	h := newHarnessSessions(t, nil, failCreate)
	if w := h.do("POST", "/api/v1/auth/register", "", map[string]string{"email": "erin@example.com", "password": "password123"}); w.Code != http.StatusCreated {
		t.Fatal(w.Body)
	}
	w := h.do("POST", "/api/v1/auth/login", "", map[string]string{"email": "erin@example.com", "password": "password123"})
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d", w.Code)
	}
	if len(h.history.rows) != 1 || h.history.rows[0].revokedAt == nil {
		t.Fatal("orphaned audit row should be revoked")
	}
}

func TestRegisterAndLoginErrors(t *testing.T) {
	h := newHarness(t)
	reg := func(email, pw string) int {
		return h.do("POST", "/api/v1/auth/register", "", map[string]string{"email": email, "password": pw}).Code
	}
	if c := reg("frank@example.com", "password123"); c != http.StatusCreated {
		t.Fatalf("register = %d", c)
	}
	if c := reg("FRANK@example.com", "password123"); c != http.StatusConflict {
		t.Fatalf("duplicate = %d", c)
	}
	if c := reg("not-an-email", "password123"); c != http.StatusBadRequest {
		t.Fatalf("bad email = %d", c)
	}
	if c := reg("g@example.com", "short"); c != http.StatusBadRequest {
		t.Fatalf("short pw = %d", c)
	}
	if c := reg("g@example.com", strings.Repeat("a", 73)); c != http.StatusBadRequest {
		t.Fatalf("long pw = %d", c)
	}

	login := func(email, pw string) *httptest.ResponseRecorder {
		return h.do("POST", "/api/v1/auth/login", "", map[string]string{"email": email, "password": pw})
	}
	wrongPw, unknown := login("frank@example.com", "wrongpass1"), login("nobody@example.com", "password123")
	if wrongPw.Code != http.StatusUnauthorized || unknown.Code != http.StatusUnauthorized {
		t.Fatalf("codes = %d, %d", wrongPw.Code, unknown.Code)
	}
	// Same body for both: no account enumeration.
	strip := func(b []byte) string {
		var m struct {
			Error struct{ Code, Message string }
		}
		_ = json.Unmarshal(b, &m)
		return m.Error.Code + m.Error.Message
	}
	if strip(wrongPw.Body.Bytes()) != strip(unknown.Body.Bytes()) {
		t.Fatal("login errors differ between unknown email and wrong password")
	}
}

func TestProfileValidation(t *testing.T) {
	h := newHarness(t)
	tok := h.registerAndLogin("gina@example.com", "password123")

	if w := h.do("PUT", "/api/v1/users/profile", tok, map[string]string{}); w.Code != http.StatusBadRequest {
		t.Fatalf("empty = %d", w.Code)
	}
	if w := h.do("PUT", "/api/v1/users/profile", tok, map[string]string{"bio": strings.Repeat("é", 501)}); w.Code != http.StatusBadRequest {
		t.Fatalf("long bio = %d", w.Code)
	}
}

func TestStructuredAccessLog(t *testing.T) {
	h := newHarness(t)
	req := httptest.NewRequest("GET", "/healthz?secret=abc", nil)
	req.Header.Set("traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	h.srv.ServeHTTP(httptest.NewRecorder(), req)

	var rec map[string]any
	line := strings.TrimSpace(h.logs.String())
	if err := json.Unmarshal([]byte(line), &rec); err != nil {
		t.Fatalf("log line is not JSON: %q", line)
	}
	for _, k := range []string{"timestamp", "level", "message", "service", "request_id", "trace_id", "span_id", "method", "path", "status", "latency_ms", "client_ip"} {
		if _, ok := rec[k]; !ok {
			t.Errorf("missing log field %q in %v", k, rec)
		}
	}
	if rec["service"] != "iam-api" || rec["level"] != "info" || rec["trace_id"] != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("unexpected log record: %v", rec)
	}
	if strings.Contains(line, "secret=abc") {
		t.Fatal("query string must not be logged")
	}
}

func TestTraceparentHonouredOrGenerated(t *testing.T) {
	const valid = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	cases := []struct {
		name, inbound, want string // want "" means a freshly generated traceparent
	}{
		{"valid inbound is echoed", valid, valid},
		{"missing is generated", "", ""},
		{"malformed is replaced", "not-a-traceparent", ""},
		{"uppercase hex is replaced", strings.ToUpper(valid), ""},
		{"version ff is replaced", "ff-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01", ""},
		{"all-zero trace id is replaced", "00-00000000000000000000000000000000-00f067aa0ba902b7-01", ""},
		{"all-zero parent id is replaced", "00-4bf92f3577b34da6a3ce929d0e0e4736-0000000000000000-01", ""},
	}
	pattern := regexp.MustCompile(`^00-([0-9a-f]{32})-([0-9a-f]{16})-01$`)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			req := httptest.NewRequest("GET", "/healthz", nil)
			if tc.inbound != "" {
				req.Header.Set("traceparent", tc.inbound)
			}
			w := httptest.NewRecorder()
			h.srv.ServeHTTP(w, req)

			got := w.Header().Get("traceparent")
			m := pattern.FindStringSubmatch(got)
			switch {
			case m == nil:
				t.Fatalf("response traceparent %q is not a valid sampled traceparent", got)
			case tc.want != "" && got != tc.want:
				t.Fatalf("response traceparent = %q, want %q", got, tc.want)
			case tc.want == "" && got == tc.inbound:
				t.Fatalf("invalid inbound traceparent %q was echoed", tc.inbound)
			}

			var rec map[string]any
			if err := json.Unmarshal(bytes.TrimSpace(h.logs.Bytes()), &rec); err != nil {
				t.Fatalf("log line is not JSON: %q", h.logs.String())
			}
			if rec["trace_id"] != m[1] || rec["span_id"] != m[2] {
				t.Fatalf("log trace_id/span_id = %v/%v, header = %q", rec["trace_id"], rec["span_id"], got)
			}
		})
	}
}

func TestGeneratedTraceIDsAreUnique(t *testing.T) {
	h := newHarness(t)
	seen := map[string]bool{}
	for range 50 {
		w := httptest.NewRecorder()
		h.srv.ServeHTTP(w, httptest.NewRequest("GET", "/healthz", nil))
		tp := w.Header().Get("traceparent")
		if seen[tp] {
			t.Fatalf("duplicate generated traceparent %q", tp)
		}
		seen[tp] = true
	}
}
