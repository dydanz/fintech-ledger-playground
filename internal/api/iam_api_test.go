package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"fintech-ledger-playground/internal/api"
	"fintech-ledger-playground/internal/iam/admin"
	"fintech-ledger-playground/internal/iam/guard/guardtest"
	"fintech-ledger-playground/internal/iam/store"
	"fintech-ledger-playground/internal/session"
)

// --- fakes for the admin service and the IAM reads ---

// fakeIAMAdmin records each call and answers err (and stale on additions).
type fakeIAMAdmin struct {
	mu    sync.Mutex
	err   error
	stale bool
	calls []iamCall
}

type iamCall struct {
	method      string
	actor       admin.Actor
	ids         []string
	reason      string
	expiresAt   *time.Time
	update      admin.Update
	group, role any
}

func (f *fakeIAMAdmin) record(c iamCall) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, c)
	return f.err
}

func (f *fakeIAMAdmin) last(t *testing.T) iamCall {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		t.Fatal("the admin service wasn't called")
	}
	return f.calls[len(f.calls)-1]
}

func (f *fakeIAMAdmin) result(err error) (admin.Result, error) {
	if err != nil {
		return admin.Result{}, err
	}
	return admin.Result{CacheStale: f.stale}, nil
}

func (f *fakeIAMAdmin) AddMember(_ context.Context, a admin.Actor, g, u string, exp *time.Time, reason string) (admin.Result, error) {
	return f.result(f.record(iamCall{method: "AddMember", actor: a, ids: []string{g, u}, reason: reason, expiresAt: exp}))
}
func (f *fakeIAMAdmin) RemoveMember(_ context.Context, a admin.Actor, g, u, reason string) error {
	return f.record(iamCall{method: "RemoveMember", actor: a, ids: []string{g, u}, reason: reason})
}
func (f *fakeIAMAdmin) AddGroupRole(_ context.Context, a admin.Actor, g, r, reason string) (admin.Result, error) {
	return f.result(f.record(iamCall{method: "AddGroupRole", actor: a, ids: []string{g, r}, reason: reason}))
}
func (f *fakeIAMAdmin) RemoveGroupRole(_ context.Context, a admin.Actor, g, r, reason string) error {
	return f.record(iamCall{method: "RemoveGroupRole", actor: a, ids: []string{g, r}, reason: reason})
}
func (f *fakeIAMAdmin) AddRoleAccess(_ context.Context, a admin.Actor, r, acc, reason string) (admin.Result, error) {
	return f.result(f.record(iamCall{method: "AddRoleAccess", actor: a, ids: []string{r, acc}, reason: reason}))
}
func (f *fakeIAMAdmin) RemoveRoleAccess(_ context.Context, a admin.Actor, r, acc, reason string) error {
	return f.record(iamCall{method: "RemoveRoleAccess", actor: a, ids: []string{r, acc}, reason: reason})
}
func (f *fakeIAMAdmin) CreateGroup(_ context.Context, a admin.Actor, g store.Group, reason string) (store.Group, error) {
	g.ID = "00000000-0000-4000-8000-0000000000a1"
	return g, f.record(iamCall{method: "CreateGroup", actor: a, reason: reason, group: g})
}
func (f *fakeIAMAdmin) UpdateGroup(_ context.Context, a admin.Actor, id string, u admin.Update, reason string) (store.Group, error) {
	return store.Group{ID: id}, f.record(iamCall{method: "UpdateGroup", actor: a, ids: []string{id}, reason: reason, update: u})
}
func (f *fakeIAMAdmin) CreateRole(_ context.Context, a admin.Actor, r store.Role, reason string) (store.Role, error) {
	r.ID = "00000000-0000-4000-8000-0000000000b1"
	return r, f.record(iamCall{method: "CreateRole", actor: a, reason: reason, role: r})
}
func (f *fakeIAMAdmin) UpdateRole(_ context.Context, a admin.Actor, id string, u admin.Update, reason string) (store.Role, error) {
	return store.Role{ID: id}, f.record(iamCall{method: "UpdateRole", actor: a, ids: []string{id}, reason: reason, update: u})
}
func (f *fakeIAMAdmin) DisableUser(_ context.Context, a admin.Actor, u, reason string) error {
	return f.record(iamCall{method: "DisableUser", actor: a, ids: []string{u}, reason: reason})
}
func (f *fakeIAMAdmin) EnableUser(_ context.Context, a admin.Actor, u, reason string) error {
	return f.record(iamCall{method: "EnableUser", actor: a, ids: []string{u}, reason: reason})
}
func (f *fakeIAMAdmin) RevokeSessions(_ context.Context, a admin.Actor, u, reason string) error {
	return f.record(iamCall{method: "RevokeSessions", actor: a, ids: []string{u}, reason: reason})
}

// fakeIAMReader knows no users, groups or roles; lists are empty. me, when
// set, is every user's /me; err, when set, fails every read.
type fakeIAMReader struct {
	me        *store.Me
	err       error
	auditSeen store.AuditFilter
	usersSeen store.UserFilter
}

func (f *fakeIAMReader) ListUsers(_ context.Context, uf store.UserFilter) (store.UserPage, error) {
	f.usersSeen = uf
	return store.UserPage{Users: []store.UserSummary{}}, f.err
}
func (f *fakeIAMReader) User(context.Context, string) (store.UserDetail, error) {
	return store.UserDetail{}, errors.Join(f.err, store.ErrNotFound)
}
func (f *fakeIAMReader) ListGroups(context.Context) ([]store.GroupSummary, error) {
	return []store.GroupSummary{}, f.err
}
func (f *fakeIAMReader) Group(context.Context, string) (store.GroupDetail, error) {
	return store.GroupDetail{}, errors.Join(f.err, store.ErrNotFound)
}
func (f *fakeIAMReader) ListRoles(context.Context) ([]store.RoleSummary, error) {
	return []store.RoleSummary{}, f.err
}
func (f *fakeIAMReader) Role(context.Context, string) (store.RoleDetail, error) {
	return store.RoleDetail{}, errors.Join(f.err, store.ErrNotFound)
}
func (f *fakeIAMReader) ListAccess(context.Context, string, string) ([]store.AccessEntry, error) {
	return []store.AccessEntry{}, f.err
}
func (f *fakeIAMReader) ListAudit(_ context.Context, af store.AuditFilter) (store.AuditPage, error) {
	f.auditSeen = af
	return store.AuditPage{Rows: []store.AuditRow{}}, f.err
}
func (f *fakeIAMReader) Me(_ context.Context, userID string) (store.Me, error) {
	if f.err != nil {
		return store.Me{}, f.err
	}
	if f.me == nil {
		return store.Me{}, store.ErrNotFound
	}
	m := *f.me
	m.User.ID = userID
	return m, nil
}

// iamHarness is the harness with its admin and reader fakes in reach.
type iamHarness struct {
	*harness
	admin  *fakeIAMAdmin
	reader *fakeIAMReader
}

func newIAMHarness(t *testing.T) *iamHarness {
	t.Helper()
	fa, fr := &fakeIAMAdmin{}, &fakeIAMReader{}
	h := newHarnessWith(t, func(d *api.Deps) { d.IAM.Admin, d.IAM.Reader = fa, fr })
	return &iamHarness{harness: h, admin: fa, reader: fr}
}

// login stores a session for userID holding the codes of roles.
func (h *iamHarness) login(userID string, roles ...string) string {
	h.t.Helper()
	var codes []string
	for _, r := range roles {
		codes = append(codes, guardtest.Codes(r)...)
	}
	tok := guardtest.Token(h.t)
	guardtest.Login(h.t, h.rdb, tok, userID, codes...)
	return tok
}

func errorCode(t *testing.T, body []byte) string {
	t.Helper()
	var e struct {
		Error struct{ Code string } `json:"error"`
	}
	if err := json.Unmarshal(body, &e); err != nil {
		t.Fatalf("not an error envelope: %s", body)
	}
	return e.Error.Code
}

const (
	actorID  = "00000000-0000-4000-8000-0000000000aa"
	targetID = "00000000-0000-4000-8000-0000000000bb"
	groupID  = "00000000-0000-4000-8000-0000000000cc"
	roleID   = "00000000-0000-4000-8000-0000000000dd"
	accessID = "00000000-0000-4000-8000-0000000000ee"
	aReason  = "TICKET-42: access review"
)

// --- tests ---

// The 22 codes of plan M3.2 are in the catalog, one per route, granted as
// planned: auditors get the GETs, IAM admins everything, customers /me.
// (TestIAMRoutesBehindTheGuard walks the routes themselves.)
func TestIAMCatalogCodes(t *testing.T) {
	read := []string{"iam.users.list", "iam.users.get", "iam.groups.list", "iam.groups.get", "iam.roles.list", "iam.roles.get",
		"iam.access.list", "iam.audit.list"}
	change := []string{"iam.users.disable", "iam.users.enable", "iam.users.revoke_sessions", "iam.groups.create", "iam.groups.update",
		"iam.groups.members.put", "iam.groups.members.delete", "iam.groups.roles.put", "iam.groups.roles.delete",
		"iam.roles.create", "iam.roles.update", "iam.roles.access.put", "iam.roles.access.delete"}
	auditor, iamAdmin, customer := guardtest.Codes("auditor"), guardtest.Codes("iam-admin"), guardtest.Codes("customer")
	for _, c := range read {
		if !slices.Contains(auditor, c) || !slices.Contains(iamAdmin, c) {
			t.Errorf("%s: want granted to auditor and iam-admin", c)
		}
	}
	for _, c := range change {
		if slices.Contains(auditor, c) || !slices.Contains(iamAdmin, c) {
			t.Errorf("%s: want granted to iam-admin only", c)
		}
	}
	if !slices.Contains(customer, "iam.me.read") {
		t.Error("iam.me.read: want granted to customer")
	}
	var all []string
	for _, c := range append(append(guardtest.Codes("auditor"), iamAdmin...), customer...) {
		if strings.HasPrefix(c, "iam.") && !strings.HasPrefix(c, "iam.profile.") && !strings.HasPrefix(c, "iam.password.") &&
			!strings.HasPrefix(c, "iam.session.") && !slices.Contains(all, c) {
			all = append(all, c)
		}
	}
	if len(all) != 22 || len(read)+len(change)+1 != 22 {
		t.Errorf("%d admin and self codes granted (%v), want 22", len(all), all)
	}
}

// An auditor reads but can't change: every change route answers 403 and
// the service isn't called (plan M3.2, TestAuditorCannotChange).
func TestAuditorCannotChange(t *testing.T) {
	h := newIAMHarness(t)
	tok := h.login(actorID, "customer", "auditor")
	changes := []struct{ method, path string }{
		{"PUT", "/api/v1/iam/groups/" + groupID + "/members/" + targetID},
		{"DELETE", "/api/v1/iam/groups/" + groupID + "/members/" + targetID},
		{"PUT", "/api/v1/iam/groups/" + groupID + "/roles/" + roleID},
		{"DELETE", "/api/v1/iam/groups/" + groupID + "/roles/" + roleID},
		{"PUT", "/api/v1/iam/roles/" + roleID + "/access/" + accessID},
		{"DELETE", "/api/v1/iam/roles/" + roleID + "/access/" + accessID},
		{"POST", "/api/v1/iam/groups"}, {"PATCH", "/api/v1/iam/groups/" + groupID},
		{"POST", "/api/v1/iam/roles"}, {"PATCH", "/api/v1/iam/roles/" + roleID},
		{"POST", "/api/v1/iam/users/" + targetID + "/disable"}, {"POST", "/api/v1/iam/users/" + targetID + "/enable"},
		{"POST", "/api/v1/iam/users/" + targetID + "/sessions/revoke"},
	}
	for _, c := range changes {
		if w := h.do(c.method, c.path, tok, map[string]string{"reason": aReason}); w.Code != http.StatusForbidden {
			t.Errorf("auditor %s %s: %d, want 403", c.method, c.path, w.Code)
		}
	}
	if len(h.admin.calls) != 0 {
		t.Fatalf("the admin service was called %d times", len(h.admin.calls))
	}
	if n := strings.Count(h.logs.String(), `"reason":"not_granted"`); n != len(changes) {
		t.Errorf("%d iam.authz not_granted events, want %d", n, len(changes))
	}
	for _, p := range []string{"/api/v1/iam/users", "/api/v1/iam/groups", "/api/v1/iam/roles", "/api/v1/iam/access", "/api/v1/iam/audit"} {
		if w := h.do("GET", p, tok, nil); w.Code != http.StatusOK {
			t.Errorf("auditor GET %s: %d %s, want 200", p, w.Code, w.Body)
		}
	}
}

// Each admin error answers its status and code (plan M3.2's mapping).
func TestErrorMapping(t *testing.T) {
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{admin.ErrReasonRequired, 400, "reason_required"},
		{fmt.Errorf("%w: expires_at must be in the future", admin.ErrInvalid), 400, "invalid_request"},
		{admin.ErrSelfChange, 403, "self_change"},
		{admin.ErrNotFound, 404, "not_found"},
		{admin.ErrConflict, 409, "conflict"},
		{admin.ErrLastAdmin, 409, "last_admin"},
		{fmt.Errorf("%w: redis down", admin.ErrUnavailable), 503, "session_store_unavailable"},
		{errors.New("admin: commit: connection reset"), 503, "unavailable"},
	}
	routes := []struct{ method, path string }{
		{"PUT", "/api/v1/iam/groups/" + groupID + "/members/" + targetID},
		{"DELETE", "/api/v1/iam/groups/" + groupID + "/roles/" + roleID},
		{"POST", "/api/v1/iam/users/" + targetID + "/disable"},
		{"POST", "/api/v1/iam/roles"},
	}
	for _, c := range cases {
		t.Run(c.code+"/"+c.err.Error(), func(t *testing.T) {
			h := newIAMHarness(t)
			h.admin.err = c.err
			tok := h.login(actorID, "customer", "iam-admin")
			for _, r := range routes {
				w := h.do(r.method, r.path, tok, map[string]string{"reason": aReason})
				if w.Code != c.status || errorCode(t, w.Body.Bytes()) != c.code {
					t.Errorf("%s %s: %d %s, want %d %s", r.method, r.path, w.Code, w.Body, c.status, c.code)
				}
				if strings.Contains(w.Body.String(), "connection reset") || strings.Contains(w.Body.String(), "redis down") {
					t.Errorf("%s %s: the internal error leaked: %s", r.method, r.path, w.Body)
				}
			}
		})
	}
}

// A change passes the actor, the ids and the reason through, and answers
// the cache state; DELETE takes its reason from the query too.
func TestIAMChangesReachTheService(t *testing.T) {
	h := newIAMHarness(t)
	tok := h.login(actorID, "customer", "iam-admin")

	exp := time.Now().Add(30 * 24 * time.Hour).UTC().Truncate(time.Second)
	w := h.do("PUT", "/api/v1/iam/groups/"+groupID+"/members/"+targetID, tok, map[string]any{"reason": aReason, "expires_at": exp})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"cache":"fresh"`) {
		t.Fatalf("put member: %d %s", w.Code, w.Body)
	}
	c := h.admin.last(t)
	if c.method != "AddMember" || c.actor.UserID != actorID || c.actor.RequestID == "" || c.actor.UserAgent != "api-test/1.0" ||
		!slices.Equal(c.ids, []string{groupID, targetID}) || c.reason != aReason || c.expiresAt == nil || !c.expiresAt.Equal(exp) {
		t.Fatalf("call = %+v", c)
	}

	h.admin.stale = true
	if w := h.do("PUT", "/api/v1/iam/roles/"+roleID+"/access/"+accessID, tok, map[string]string{"reason": aReason}); w.Code != 200 ||
		!strings.Contains(w.Body.String(), `"cache":"stale"`) {
		t.Fatalf("stale grant: %d %s", w.Code, w.Body)
	}

	if w := h.do("DELETE", "/api/v1/iam/groups/"+groupID+"/members/"+targetID+"?reason=TICKET-43+offboarding", tok, nil); w.Code != http.StatusNoContent {
		t.Fatalf("delete member: %d %s", w.Code, w.Body)
	}
	if c := h.admin.last(t); c.method != "RemoveMember" || c.reason != "TICKET-43 offboarding" {
		t.Fatalf("call = %+v", c)
	}

	w = h.do("POST", "/api/v1/iam/roles", tok, map[string]any{"code": "payments-viewer", "name": "Payments viewer", "privileged": true, "reason": aReason})
	if w.Code != http.StatusCreated || !strings.Contains(w.Body.String(), `"privileged":true`) {
		t.Fatalf("create role: %d %s", w.Code, w.Body)
	}
	if r := h.admin.last(t).role.(store.Role); r.Code != "payments-viewer" || !r.Privileged {
		t.Fatalf("role = %+v", r)
	}

	name := "Ops (EU)"
	if w := h.do("PATCH", "/api/v1/iam/groups/"+groupID, tok, map[string]any{"name": name, "reason": aReason}); w.Code != http.StatusOK {
		t.Fatalf("update group: %d %s", w.Code, w.Body)
	}
	if u := h.admin.last(t).update; u.Name == nil || *u.Name != name || u.Description != nil {
		t.Fatalf("update = %+v", u)
	}

	// A body that isn't JSON is refused before the service; no body at all
	// reaches it with no reason (it answers reason_required).
	n := len(h.admin.calls)
	if w := h.do("POST", "/api/v1/iam/users/"+targetID+"/disable", tok, "not an object"); w.Code != 400 {
		t.Fatalf("bad body: %d", w.Code)
	}
	if len(h.admin.calls) != n {
		t.Fatal("a bad body reached the service")
	}
	if w := h.do("POST", "/api/v1/iam/users/"+targetID+"/disable", tok, nil); w.Code != http.StatusNoContent || h.admin.last(t).reason != "" {
		t.Fatalf("no body: %d", w.Code)
	}
}

// /me lists the pages and APIs apart, with the session's expiry from Redis.
func TestMeShape(t *testing.T) {
	h := newIAMHarness(t)
	h.reader.me = &store.Me{User: store.MeUser{Email: "ops@example.com", Status: "active"},
		Groups: []store.MeGroup{{Code: "operations", Name: "Operations"}}, Roles: []string{"customer", "ops-viewer"},
		API: []string{"console.ops.monitor.read", "iam.me.read"}, Pages: []string{"page.monitor"}}
	tok := h.login(actorID, "customer")
	h.mr.FastForward(10 * time.Minute) // the idle key has 20 min left, the session 5 h 50 min
	w := h.do("GET", "/api/v1/iam/me", tok, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("me: %d %s", w.Code, w.Body)
	}
	var me struct {
		User   struct{ ID string }
		Groups []struct{ Code string }
		Roles  []string
		Access struct {
			API   []string `json:"api"`
			Pages []string `json:"pages"`
		}
		Session struct {
			ExpiresAt     time.Time `json:"expires_at"`
			IdleExpiresAt time.Time `json:"idle_expires_at"`
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &me); err != nil {
		t.Fatal(err)
	}
	if me.User.ID != actorID || len(me.Groups) != 1 || !slices.Equal(me.Access.Pages, []string{"page.monitor"}) ||
		!slices.Contains(me.Access.API, "iam.me.read") {
		t.Fatalf("me = %s", w.Body)
	}
	// The guard's request renewed the idle key to 30 min; the session keeps
	// its 6 h from login (miniredis time moved 10 min, the clock didn't).
	idle, abs := time.Until(me.Session.IdleExpiresAt), time.Until(me.Session.ExpiresAt)
	if idle < session.IdleTimeout-2*time.Second || idle > session.IdleTimeout+time.Second {
		t.Errorf("idle expiry in %v, want about %v", idle, session.IdleTimeout)
	}
	if want := 6*time.Hour - 10*time.Minute; abs < want-2*time.Second || abs > want+time.Second {
		t.Errorf("session expiry in %v, want about %v", abs, want)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Error("me must not be cached")
	}
}

// The list filters are checked before the store sees them.
func TestIAMListFilters(t *testing.T) {
	h := newIAMHarness(t)
	tok := h.login(actorID, "customer", "auditor")
	bad := []string{
		"/api/v1/iam/users?status=gone", "/api/v1/iam/users?cursor=nope",
		"/api/v1/iam/audit?actor=bob", "/api/v1/iam/audit?from=yesterday", "/api/v1/iam/audit?cursor=-1",
		"/api/v1/iam/audit?cursor=abc", "/api/v1/iam/access?kind=table",
	}
	for _, p := range bad {
		if w := h.do("GET", p, tok, nil); w.Code != 400 || errorCode(t, w.Body.Bytes()) != "invalid_request" {
			t.Errorf("GET %s: %d %s, want 400 invalid_request", p, w.Code, w.Body)
		}
	}
	w := h.do("GET", "/api/v1/iam/audit?actor=system&target="+targetID+"&action=group.member_added&from=2026-12-01T00:00:00Z&to=2026-12-06T00:00:00Z&cursor=250", tok, nil)
	if w.Code != 200 {
		t.Fatalf("audit: %d %s", w.Code, w.Body)
	}
	f := h.reader.auditSeen
	if f.ActorKind != "system" || f.ActorUserID != "" || f.Target != targetID || f.Action != "group.member_added" || f.Before != 250 ||
		!f.From.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) || !f.To.Equal(time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("filter = %+v", f)
	}
	if w := h.do("GET", "/api/v1/iam/audit?actor="+actorID, tok, nil); w.Code != 200 || h.reader.auditSeen.ActorUserID != actorID {
		t.Fatalf("audit by user: %d %+v", w.Code, h.reader.auditSeen)
	}
	if w := h.do("GET", "/api/v1/iam/users?q=+ali+&group=operations&status=active", tok, nil); w.Code != 200 ||
		h.reader.usersSeen != (store.UserFilter{Q: "ali", Group: "operations", Status: "active"}) {
		t.Fatalf("users: %d %+v", w.Code, h.reader.usersSeen)
	}
	// A store failure on a read is a 503, not echoed.
	h.reader.err = errors.New("list audit: connection refused")
	if w := h.do("GET", "/api/v1/iam/audit", tok, nil); w.Code != 503 || strings.Contains(w.Body.String(), "refused") {
		t.Fatalf("store failure: %d %s", w.Code, w.Body)
	}
}
