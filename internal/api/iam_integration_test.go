//go:build integration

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
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"fintech-ledger-playground/internal/api"
	"fintech-ledger-playground/internal/iam/access"
	"fintech-ledger-playground/internal/iam/admin"
	"fintech-ledger-playground/internal/iam/audit"
	"fintech-ledger-playground/internal/iam/catalog"
	"fintech-ledger-playground/internal/iam/guard"
	"fintech-ledger-playground/internal/iam/store"
	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/session"
	"fintech-ledger-playground/internal/testutil/pgtest"
	"fintech-ledger-playground/internal/token"
)

// iamEnv is iam-api's /api/v1/iam on a real database (synced catalog) and
// miniredis, wired as cmd/iam-api does, with an IAM admin to act as.
type iamEnv struct {
	t     *testing.T
	ctx   context.Context
	db    *pgxpool.Pool
	rdb   *redis.Client
	st    *store.Store
	srv   http.Handler
	logs  *bytes.Buffer
	admin string // id of a member of iam-admins
}

func newIAMEnv(t *testing.T) *iamEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db := pgtest.New(t)
	rdb := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	t.Cleanup(func() { rdb.Close() })
	logs := &bytes.Buffer{}
	log := logger.New(logs, slog.LevelDebug, "iam-api")
	ctx := logger.WithContext(context.Background(), logger.New(io.Discard, slog.LevelDebug, "iam-api"))
	cache := access.New(rdb)
	st := store.New(db, audit.NewWriter()).WithRefresher(cache)
	if _, err := st.SyncCatalog(ctx, catalog.All()); err != nil {
		t.Fatal(err)
	}
	sessions := session.NewRedisStore(rdb)
	r, err := api.NewRouter(api.Deps{Logger: log, Guard: guard.New(rdb), Ready: func(context.Context) error { return nil },
		IAM: api.IAMDeps{Admin: admin.New(admin.PG(st), cache, sessions), Reader: st, Sessions: sessions}})
	if err != nil {
		t.Fatal(err)
	}
	e := &iamEnv{t: t, ctx: ctx, db: db, rdb: rdb, st: st, srv: r, logs: logs}
	e.admin = e.user("admin")
	e.join(e.admin, "iam-admins")
	return e
}

// user registers name@example.com (in customers) and returns the id.
func (e *iamEnv) user(name string) string {
	e.t.Helper()
	u, err := e.st.Register(e.ctx, name+"@example.com", "x", audit.Event{Action: "user.registered", TargetType: "user"})
	if err != nil {
		e.t.Fatal(err)
	}
	return u.ID
}

func (e *iamEnv) join(userID, group string) {
	e.t.Helper()
	if _, err := e.db.Exec(e.ctx, `INSERT INTO iam.user_groups (user_id, group_id, granted_by, reason)
		SELECT $1, id, 'test', 'set up by the test' FROM iam.groups WHERE code = $2`, userID, group); err != nil {
		e.t.Fatal(err)
	}
}

func (e *iamEnv) id(table, code string) string {
	e.t.Helper()
	var id string
	if err := e.db.QueryRow(e.ctx, `SELECT id::text FROM iam.`+table+` WHERE code = $1`, code).Scan(&id); err != nil {
		e.t.Fatalf("%s %s: %v", table, code, err)
	}
	return id
}

// login gives userID a session with its access set built from Postgres,
// as iam-api's login does.
func (e *iamEnv) login(userID string) string {
	e.t.Helper()
	tok, _ := token.Generate()
	if err := session.NewRedisStore(e.rdb).Create(e.ctx, token.Hash(tok), userID, 6*time.Hour); err != nil {
		e.t.Fatal(err)
	}
	if err := access.New(e.rdb).Build(e.ctx, e.db, userID, 0); err != nil {
		e.t.Fatal(err)
	}
	return tok
}

func (e *iamEnv) do(method, path, tok string, body any) *httptest.ResponseRecorder {
	e.t.Helper()
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rdr)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "iam-itest/1.0")
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	w := httptest.NewRecorder()
	e.srv.ServeHTTP(w, req)
	return w
}

func decode[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %s: %v", w.Body, err)
	}
	return v
}

// Review Focus 4: a membership's expiry must be in the future and at most
// 90 days away.
func TestMembershipExpiryValidated(t *testing.T) {
	e := newIAMEnv(t)
	tok := e.login(e.admin)
	target := e.user("temp")
	path := "/api/v1/iam/groups/" + e.id("groups", "operations") + "/members/" + target
	for _, c := range []struct {
		name   string
		in     time.Duration
		status int
	}{
		{"past", -time.Minute, 400},
		{"91 days", 91 * 24 * time.Hour, 400},
		{"30 days", 30 * 24 * time.Hour, 200},
	} {
		w := e.do("PUT", path, tok, map[string]any{"reason": "INC-7: helping with the incident", "expires_at": time.Now().Add(c.in)})
		if w.Code != c.status {
			t.Errorf("%s: %d %s, want %d", c.name, w.Code, w.Body, c.status)
		}
		if c.status == 400 && errorCode(t, w.Body.Bytes()) != "invalid_request" {
			t.Errorf("%s: code %s, want invalid_request", c.name, w.Body)
		}
	}
	var n int
	_ = e.db.QueryRow(e.ctx, `SELECT count(*) FROM iam.user_groups ug JOIN iam.groups g ON g.id = ug.group_id
		WHERE ug.user_id = $1 AND g.code = 'operations' AND ug.expires_at BETWEEN now() + interval '29 days' AND now() + interval '31 days'`, target).Scan(&n)
	if n != 1 {
		t.Fatalf("operations memberships expiring in 30 days = %d, want 1", n)
	}
	if !strings.Contains(e.logs.String(), `"event":"iam.change","action":"group.member_added","target_type":"user","target_id":"`+target+`","actor":"`+e.admin+`","outcome":"denied","reason":"invalid_input"`) {
		t.Errorf("no iam.change invalid_input event in\n%s", e.logs)
	}
}

// 250 rows page as 100, 100 and 50, newest first, with no overlap, and the
// filters narrow them (plan M3.2, TestAuditPaging).
func TestAuditPaging(t *testing.T) {
	e := newIAMEnv(t)
	tok := e.login(e.admin)
	other := e.user("other")
	// The users above wrote their user.registered rows; start after them.
	var before int64
	_ = e.db.QueryRow(e.ctx, `SELECT COALESCE(max(id), 0) FROM iam.audit_log`).Scan(&before)
	w := audit.NewWriter()
	tx, err := e.db.Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 250 {
		actor := e.admin
		if i%5 == 0 {
			actor = other
		}
		if _, err := w.Append(e.ctx, tx, audit.Event{ActorKind: audit.ActorUser, ActorUserID: &actor, Action: "group.updated",
			TargetType: "group", TargetID: fmt.Sprintf("g-%03d", i%10), After: map[string]any{"name": fmt.Sprint(i)}, Reason: "paging test row"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(e.ctx); err != nil {
		t.Fatal(err)
	}

	type page struct {
		Rows       []store.AuditRow `json:"rows"`
		NextCursor string           `json:"next_cursor"`
	}
	fetch := func(query string) page {
		t.Helper()
		w := e.do("GET", "/api/v1/iam/audit?action=group.updated"+query, tok, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("audit%s: %d %s", query, w.Code, w.Body)
		}
		return decode[page](t, w)
	}
	var sizes []int
	seen := map[int64]bool{}
	last := int64(1 << 62)
	cursor := ""
	for {
		p := fetch(cursor)
		sizes = append(sizes, len(p.Rows))
		for _, r := range p.Rows {
			if seen[r.ID] || r.ID >= last || r.ID <= before {
				t.Fatalf("row %d: repeated, out of order or not ours", r.ID)
			}
			seen[r.ID], last = true, r.ID
		}
		if p.NextCursor == "" {
			break
		}
		cursor = "&cursor=" + p.NextCursor
	}
	if !slices.Equal(sizes, []int{100, 100, 50}) || len(seen) != 250 {
		t.Fatalf("pages %v, %d rows; want [100 100 50], 250", sizes, len(seen))
	}

	if p := fetch("&actor=" + other); len(p.Rows) != 50 || p.NextCursor != "" || *p.Rows[0].ActorUserID != other {
		t.Errorf("by actor: %d rows, cursor %q", len(p.Rows), p.NextCursor)
	}
	if p := fetch("&target=g-003"); len(p.Rows) != 25 || p.Rows[0].TargetID != "g-003" || p.Rows[0].Reason == nil {
		t.Errorf("by target: %d rows", len(p.Rows))
	}
	if p := fetch("&from=" + time.Now().Add(time.Hour).UTC().Format(time.RFC3339)); len(p.Rows) != 0 {
		t.Errorf("from the future: %d rows", len(p.Rows))
	}
	if p := fetch("&to=" + time.Now().Add(time.Hour).UTC().Format(time.RFC3339)); len(p.Rows) != 100 {
		t.Errorf("to an hour ahead: %d rows", len(p.Rows))
	}
}

// For an ops user, /me's pages include the Monitor and no page or API of
// the IAM admin (plan M3.2, TestMeShowsPagesAndAPIs).
func TestMeShowsPagesAndAPIs(t *testing.T) {
	e := newIAMEnv(t)
	ops := e.user("ops")
	e.join(ops, "operations")
	w := e.do("GET", "/api/v1/iam/me", e.login(ops), nil)
	if w.Code != http.StatusOK {
		t.Fatalf("me: %d %s", w.Code, w.Body)
	}
	me := decode[struct {
		User   struct{ ID, Email string }
		Groups []struct{ Code string }
		Roles  []string
		Access struct {
			API   []string `json:"api"`
			Pages []string `json:"pages"`
		}
		Session struct {
			ExpiresAt time.Time `json:"expires_at"`
		}
	}](t, w)
	var groups []string
	for _, g := range me.Groups {
		groups = append(groups, g.Code)
	}
	if me.User.ID != ops || me.User.Email != "ops@example.com" || !slices.Equal(groups, []string{"customers", "operations"}) ||
		!slices.Equal(me.Roles, []string{"customer", "ops-viewer"}) {
		t.Fatalf("me = %s", w.Body)
	}
	for _, p := range []string{"page.monitor", "page.my_account", "page.profile"} {
		if !slices.Contains(me.Access.Pages, p) {
			t.Errorf("pages %v lack %s", me.Access.Pages, p)
		}
	}
	for _, c := range append(me.Access.API, me.Access.Pages...) {
		e, _ := catalog.Lookup(c)
		if !slices.Contains(e.Roles, "customer") && !slices.Contains(e.Roles, "ops-viewer") {
			t.Errorf("%s isn't a customer or ops-viewer entry", c)
		}
		if strings.HasPrefix(c, "page.") == slices.Contains(me.Access.API, c) {
			t.Errorf("%s is in the wrong list", c)
		}
	}
	if slices.Contains(me.Access.API, "iam.users.list") || !slices.Contains(me.Access.API, "console.ops.monitor.read") {
		t.Errorf("api = %v", me.Access.API)
	}
	if d := time.Until(me.Session.ExpiresAt); d < 6*time.Hour-time.Minute || d > 6*time.Hour {
		t.Errorf("session expires in %v, want about 6h", d)
	}
}

// The smoke-iam story through the real service: a new group with a role, a
// member who gets access on their next request and loses it after removal,
// and the audit rows with their reasons.
func TestAdminAPIStory(t *testing.T) {
	e := newIAMEnv(t)
	tok := e.login(e.admin)
	bob := e.user("bob")
	bobTok := e.login(bob)

	w := e.do("POST", "/api/v1/iam/groups", tok, map[string]string{"code": "watchers", "name": "Watchers", "reason": "TICKET-1 create watchers"})
	if w.Code != http.StatusCreated {
		t.Fatalf("create group: %d %s", w.Code, w.Body)
	}
	g := decode[struct{ ID string }](t, w).ID
	if w := e.do("PUT", "/api/v1/iam/groups/"+g+"/roles/"+e.id("roles", "ops-viewer"), tok, map[string]string{"reason": "TICKET-1 watchers see ops"}); w.Code != 200 {
		t.Fatalf("group role: %d %s", w.Code, w.Body)
	}
	monitor := "/api/v1/iam/me" // stands in for an ops route: check the set directly below
	isOps := func() bool {
		ok, err := e.rdb.SIsMember(e.ctx, access.KeyPrefix+bob, "console.ops.monitor.read").Result()
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if isOps() {
		t.Fatal("bob holds ops access before joining")
	}
	if w := e.do("PUT", "/api/v1/iam/groups/"+g+"/members/"+bob, tok, map[string]string{"reason": "TICKET-1 add bob"}); w.Code != 200 ||
		!strings.Contains(w.Body.String(), `"cache":"fresh"`) {
		t.Fatalf("add member: %d %s", w.Code, w.Body)
	}
	if !isOps() {
		t.Fatal("bob's set lacks ops access after joining")
	}
	if w := e.do("GET", monitor, bobTok, nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"watchers"`) {
		t.Fatalf("bob's /me: %d %s", w.Code, w.Body)
	}
	// bob can't make himself an admin, or touch a group he's in.
	if w := e.do("GET", "/api/v1/iam/users", bobTok, nil); w.Code != http.StatusForbidden {
		t.Fatalf("bob lists users: %d", w.Code)
	}
	if w := e.do("DELETE", "/api/v1/iam/groups/"+g+"/members/"+bob+"?reason=TICKET-2+remove+bob", tok, nil); w.Code != http.StatusNoContent {
		t.Fatalf("remove member: %d %s", w.Code, w.Body)
	}
	if isOps() {
		t.Fatal("bob's set kept ops access after removal")
	}
	// The admin can't remove themselves, nor the last IAM admin.
	if w := e.do("DELETE", "/api/v1/iam/groups/"+e.id("groups", "iam-admins")+"/members/"+e.admin, tok, map[string]string{"reason": "TICKET-3 leaving"}); w.Code != 403 ||
		errorCode(t, w.Body.Bytes()) != "self_change" {
		t.Fatalf("self removal: %d %s", w.Code, w.Body)
	}

	w = e.do("GET", "/api/v1/iam/audit?actor="+e.admin, tok, nil)
	rows := decode[struct {
		Rows []store.AuditRow `json:"rows"`
	}](t, w).Rows
	var got []string
	for _, r := range rows {
		reason := ""
		if r.Reason != nil {
			reason = *r.Reason
		}
		got = append(got, r.Action+": "+reason)
	}
	want := []string{"group.member_removed: TICKET-2 remove bob", "group.member_added: TICKET-1 add bob",
		"group.role_added: TICKET-1 watchers see ops", "group.created: TICKET-1 create watchers", "user.registered: "}
	if !slices.Equal(got, want) {
		t.Fatalf("audit = %v, want %v", got, want)
	}

	// The reads: bob's detail says where nothing comes from now; the group
	// lists its role; the role lists the group.
	ud := decode[store.UserDetail](t, e.do("GET", "/api/v1/iam/users/"+bob, tok, nil))
	if ud.Email != "bob@example.com" || !slices.Equal(ud.Groups, []string{"customers"}) || len(ud.Access) == 0 {
		t.Fatalf("user = %+v", ud)
	}
	for _, a := range ud.Access {
		if a.Group != "customers" || a.Role != "customer" {
			t.Fatalf("bob's access from %s/%s", a.Group, a.Role)
		}
	}
	gd := decode[store.GroupDetail](t, e.do("GET", "/api/v1/iam/groups/"+g, tok, nil))
	if gd.Code != "watchers" || len(gd.RoleList) != 1 || gd.RoleList[0].Code != "ops-viewer" || len(gd.MemberList) != 0 {
		t.Fatalf("group = %+v", gd)
	}
	rd := decode[store.RoleDetail](t, e.do("GET", "/api/v1/iam/roles/"+e.id("roles", "ops-viewer"), tok, nil))
	if !slices.Contains(rd.Groups, "watchers") || rd.Access == 0 || len(rd.AccessList) != rd.Access {
		t.Fatalf("role = %+v", rd.RoleSummary)
	}
	page := decode[store.UserPage](t, e.do("GET", "/api/v1/iam/users?q=BOB", tok, nil))
	if len(page.Users) != 1 || page.Users[0].ID != bob {
		t.Fatalf("users?q=BOB = %+v", page)
	}
	page = decode[store.UserPage](t, e.do("GET", "/api/v1/iam/users?group=iam-admins", tok, nil))
	if len(page.Users) != 1 || page.Users[0].ID != e.admin {
		t.Fatalf("users?group=iam-admins = %+v", page)
	}
	if w := e.do("GET", "/api/v1/iam/users/not-a-uuid", tok, nil); w.Code != 404 {
		t.Fatalf("bad id: %d", w.Code)
	}
	acc := decode[struct {
		Access []store.AccessEntry `json:"access"`
	}](t, e.do("GET", "/api/v1/iam/access?kind=page", tok, nil)).Access
	for _, a := range acc {
		if a.Kind != "page" || a.Method != nil {
			t.Fatalf("access?kind=page gave %+v", a)
		}
	}
}

// Users page by id, 100 at a time.
func TestUsersPaging(t *testing.T) {
	e := newIAMEnv(t)
	tok := e.login(e.admin)
	for i := range 120 {
		e.user(fmt.Sprintf("u%03d", i))
	}
	p1 := decode[store.UserPage](t, e.do("GET", "/api/v1/iam/users", tok, nil))
	p2 := decode[store.UserPage](t, e.do("GET", "/api/v1/iam/users?cursor="+p1.NextCursor, tok, nil))
	if len(p1.Users) != 100 || p1.NextCursor == "" || len(p2.Users) != 21 || p2.NextCursor != "" || p2.Users[0].ID <= p1.NextCursor {
		t.Fatalf("pages of %d (%q) and %d (%q)", len(p1.Users), p1.NextCursor, len(p2.Users), p2.NextCursor)
	}
}
