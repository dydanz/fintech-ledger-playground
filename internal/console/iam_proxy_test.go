package console_test

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"fintech-ledger-playground/internal/console"
	"fintech-ledger-playground/internal/iam/catalog"
	"fintech-ledger-playground/internal/logger"
)

// fakeIAM is iam-api's IAM API: it records each request with its escaped
// path and query, and answers every request with one canned response.
type fakeIAM struct {
	mu     sync.Mutex
	reqs   []iamReq
	status int
	body   string
}

type iamReq struct {
	method, path, query, body string
	header                    http.Header
}

func (f *fakeIAM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.reqs = append(f.reqs, iamReq{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, string(b), r.Header.Clone()})
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(f.status)
	_, _ = io.WriteString(w, f.body)
}

func (f *fakeIAM) last(t *testing.T) iamReq {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.reqs) == 0 {
		t.Fatal("iam-api received no request")
	}
	return f.reqs[len(f.reqs)-1]
}

// The console relays exactly iam-api's IAM routes: one relay per catalog
// entry under /api/v1/iam, at the same path under /console/api/iam, named
// after its access code, and each relay is in the catalog as Proxied.
func TestIAMProxyRoutesMatchCatalog(t *testing.T) {
	want := map[string]string{} // "METHOD console upstream" -> operation
	for _, e := range catalog.ForService("iam-api") {
		if e.Kind == catalog.API && strings.HasPrefix(e.Path, catalog.IAMPrefix) {
			console := catalog.ConsoleIAMPrefix + strings.TrimPrefix(e.Path, catalog.IAMPrefix)
			want[e.Method+" "+console+" "+e.Path] = catalog.ProxyOperation(e.Code)
		}
	}
	if len(want) != 22 {
		t.Fatalf("the catalog has %d IAM API routes, want 22 (A§1.2–1.3)", len(want))
	}
	got := map[string]string{}
	for _, r := range console.IAMRoutes() {
		k := r[0] + " " + r[1] + " " + r[2]
		if _, dup := got[k]; dup {
			t.Errorf("relayed twice: %s", k)
		}
		got[k] = r[3]
	}
	for k, op := range want {
		if g, ok := got[k]; !ok {
			t.Errorf("not relayed: %s", k)
		} else if g != op {
			t.Errorf("%s: operation %q, want %q", k, g, op)
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("relayed but not an IAM API route: %s", k)
		}
	}
	proxied := map[string]bool{}
	for _, e := range catalog.ForService("console") {
		if e.Kind == catalog.Proxied && strings.HasPrefix(e.Path, catalog.ConsoleIAMPrefix) {
			proxied[e.Method+" "+e.Path] = true
		}
	}
	for _, r := range console.IAMRoutes() {
		if !proxied[r[0]+" "+r[1]] {
			t.Errorf("%s %s isn't a Proxied console entry", r[0], r[1])
		}
	}
}

// A path parameter goes up as one escaped segment: it can't add a query,
// and an encoded slash matches no route at all.
func TestIAMProxyFillsParams(t *testing.T) {
	f := &fakeIAM{status: 200, body: `{"cache":"fresh"}`}
	h, _, _ := newProxyServer(t, f, time.Second)
	if w := send(t, h, "PUT", "/console/api/iam/groups/g-1/members/u%2F..%2Fx", "tok-admin", `{}`, nil); w.Code != 404 || len(f.reqs) != 0 {
		t.Fatalf("an encoded slash: %d, %d requests upstream; want a 404 and none", w.Code, len(f.reqs))
	}
	w := send(t, h, "PUT", "/console/api/iam/groups/g-1/members/u%20one%3Fx=1", "tok-admin", `{"reason":"ticket OPS-1 for the on-call"}`, nil)
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	got := f.last(t)
	if got.method != "PUT" || got.path != "/api/v1/iam/groups/g-1/members/u%20one%3Fx=1" || got.query != "" {
		t.Fatalf("reached %s %s ?%s", got.method, got.path, got.query)
	}
	if got.header.Get("Authorization") != "Bearer tok-admin" {
		t.Fatalf("Authorization %q, want the user's own token", got.header.Get("Authorization"))
	}
	if got.body != `{"reason":"ticket OPS-1 for the on-call"}` {
		t.Fatalf("body %q", got.body)
	}
}

// Review Focus 2 (M4): a write the user isn't granted is refused by
// iam-api's guard, and the refusal reaches the app unchanged. The console
// doesn't log it again: iam-api logs iam.authz.
func TestIAMProxyRelaysGuardRefusal(t *testing.T) {
	refusal := `{"error":{"code":"forbidden","message":"access denied","request_id":"r-1"}}`
	f := &fakeIAM{status: 403, body: refusal}
	h, logs, _ := newProxyServer(t, f, time.Second)
	w := send(t, h, "PUT", "/console/api/iam/groups/g-1/members/u-1", "tok-auditor", `{"reason":"an auditor trying to add someone"}`, nil)
	if w.Code != 403 || w.Body.String() != refusal {
		t.Fatalf("got %d %s, want 403 %s", w.Code, w.Body, refusal)
	}
	if strings.Contains(logs.String(), `"dependency.call"`) {
		t.Fatalf("a reachable iam-api's refusal was logged as a dependency failure:\n%s", logs)
	}
}

// Review Focus 3 (M4): a DELETE keeps its JSON body and its ?reason=, so the
// audit row gets the reason whichever the client sends.
func TestIAMProxyRelaysDeleteBody(t *testing.T) {
	f := &fakeIAM{status: 204}
	h, _, _ := newProxyServer(t, f, time.Second)
	for _, path := range []string{
		"/console/api/iam/groups/g-1/members/u-1",
		"/console/api/iam/groups/g-1/roles/r-1",
		"/console/api/iam/roles/r-1/access/a-1",
	} {
		w := send(t, h, "DELETE", path+"?reason=ticket+OPS-2", "tok-admin", `{"reason":"ticket OPS-2, left the team"}`, nil)
		if w.Code != 204 {
			t.Fatalf("%s: status %d", path, w.Code)
		}
		got := f.last(t)
		up := "/api/v1/iam" + strings.TrimPrefix(path, "/console/api/iam")
		if got.method != "DELETE" || got.path != up || got.query != "reason=ticket+OPS-2" || got.body != `{"reason":"ticket OPS-2, left the team"}` {
			t.Fatalf("%s reached %s %s ?%s body %q", path, got.method, got.path, got.query, got.body)
		}
	}
}

// The lists keep their filters and cursor; a single read drops a query it
// doesn't take.
func TestIAMProxyQueryOnlyOnLists(t *testing.T) {
	f := &fakeIAM{status: 200, body: `{}`}
	h, _, _ := newProxyServer(t, f, time.Second)
	lists := []string{"/iam/users?q=ann&group=operations&cursor=abc", "/iam/audit?actor=system&from=2026-12-01T00:00:00Z", "/iam/access?kind=page"}
	for _, p := range lists {
		send(t, h, "GET", "/console/api"+p, "tok", "", nil)
		if got, want := f.last(t).query, p[strings.Index(p, "?")+1:]; got != want {
			t.Errorf("%s: query %q, want %q", p, got, want)
		}
	}
	for _, p := range []string{"/iam/users/u-1?debug=1", "/iam/me?x=1", "/iam/groups?x=1"} {
		send(t, h, "GET", "/console/api"+p, "tok", "", nil)
		if got := f.last(t).query; got != "" {
			t.Errorf("%s: query %q passed on", p, got)
		}
	}
}

// iam-api down: a relay answers 503 upstream_unavailable and logs one
// dependency.call named after its access code, without the reason text.
func TestIAMProxyUpstreamDown(t *testing.T) {
	closed := httptest.NewServer(&fakeIAM{})
	closed.Close() // nothing listens here any more
	gin.SetMode(gin.TestMode)
	logs := &bytes.Buffer{}
	r, err := console.NewRouter(console.Deps{Logger: logger.New(logs, slog.LevelDebug, "ledger-console"), Web: builtApp(),
		Auth: console.Upstream{Name: "iam-api", BaseURL: closed.URL, Timeout: time.Second}})
	if err != nil {
		t.Fatal(err)
	}
	w := send(t, r, "POST", "/console/api/iam/users/u-1/disable", "tok-admin", `{"reason":"secret ticket text OPS-3"}`, nil)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"code":"upstream_unavailable"`) {
		t.Fatalf("iam-api down: %d %s", w.Code, w.Body)
	}
	ev := depEvent(t, logs)
	for k, want := range map[string]any{"level": "warn", "outcome": "failure", "reason": "refused", "dependency": "iam-api", "operation": "iam_users_disable"} {
		if ev[k] != want {
			t.Fatalf("dependency.call %s = %v, want %v (%v)", k, ev[k], want, ev)
		}
	}
	if strings.Contains(logs.String(), "secret ticket text") {
		t.Fatalf("the reason is in the logs:\n%s", logs)
	}
}
