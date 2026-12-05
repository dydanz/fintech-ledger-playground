// Package guardtest checks that a service's routes and the access catalog
// agree, and that the guard protects every API route (spec/2026-12-05 TRD -
// IAM §6.3). It also logs users in for tests, as iam-api's login does.
package guardtest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"fintech-ledger-playground/internal/iam/access"
	"fintech-ledger-playground/internal/iam/catalog"
	"fintech-ledger-playground/internal/session"
	"fintech-ledger-playground/internal/token"
)

// walkUser is the user WalkRoutes logs in. No service knows it, so
// handlers answer 404 or 400, never 401 or 403.
const walkUser = "00000000-0000-4000-8000-00000000c0de"

// pathParam fills every :param of a route.
const pathParam = "00000000-0000-4000-8000-0000000000f0"

// Token returns a fresh well-formed bearer token.
func Token(t testing.TB) string {
	t.Helper()
	tok, err := token.Generate()
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// Login stores a 6 h session for tok, with its idle key, and replaces
// userID's access set with codes (none: the empty placeholder), as iam-api's
// login does.
func Login(t testing.TB, rdb redis.UniversalClient, tok, userID string, codes ...string) {
	t.Helper()
	ctx := context.Background()
	if err := session.NewRedisStore(rdb).Create(ctx, token.Hash(tok), userID, 6*time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := access.New(rdb).Replace(ctx, userID, codes, 0); err != nil {
		t.Fatal(err)
	}
}

// Codes returns the stored codes the catalog grants role when an entry is
// first synced: the seed's access for that role.
func Codes(role string) []string {
	var out []string
	for _, e := range catalog.All() {
		if e.Stored() && slices.Contains(e.Roles, role) {
			out = append(out, e.Code)
		}
	}
	return out
}

// WalkRoutes checks the routes of r under prefix against
// catalog.ForService(service), both ways: a route without an entry and an
// entry without a route both fail. Then, for each route:
//   - API: without a token it answers 401; with a session whose access set
//     is empty, 403; with a session holding only the route's code, anything
//     but 401 or 403. So a route without the guard, or with the wrong code,
//     fails.
//   - Public: without a token, anything but 401 or 403.
//   - Proxied: only the entry is checked; the upstream decides the status.
//
// rdb must be the Redis the router's guard reads.
func WalkRoutes(t *testing.T, r *gin.Engine, service, prefix string, rdb redis.UniversalClient) {
	t.Helper()
	entries := map[string]catalog.Entry{}
	for _, e := range catalog.ForService(service) {
		if e.Method != "" && strings.HasPrefix(e.Path, prefix) {
			entries[e.Method+" "+e.Path] = e
		}
	}
	if len(entries) == 0 {
		t.Fatalf("the catalog has no routes for %s under %s", service, prefix)
	}
	seen := map[string]bool{}
	for _, rt := range r.Routes() {
		if !strings.HasPrefix(rt.Path, prefix) {
			continue
		}
		k := rt.Method + " " + rt.Path
		e, ok := entries[k]
		if !ok {
			t.Errorf("route %s has no catalog entry for %s", k, service)
			continue
		}
		seen[k] = true
		t.Run(k, func(t *testing.T) { check(t, r, rt, e, rdb) })
	}
	for k, e := range entries {
		if !seen[k] {
			t.Errorf("catalog entry %s (%s) has no route", e.Code, k)
		}
	}
}

func check(t *testing.T, r *gin.Engine, rt gin.RouteInfo, e catalog.Entry, rdb redis.UniversalClient) {
	segs := strings.Split(rt.Path, "/")
	for i, s := range segs {
		if strings.HasPrefix(s, ":") || strings.HasPrefix(s, "*") {
			segs[i] = pathParam
		}
	}
	path := strings.Join(segs, "/")
	do := func(tok string) int {
		var body *strings.Reader
		if rt.Method == http.MethodPost || rt.Method == http.MethodPut || rt.Method == http.MethodPatch {
			body = strings.NewReader("{}")
		} else {
			body = strings.NewReader("")
		}
		req := httptest.NewRequest(rt.Method, path, body)
		req.Header.Set("Content-Type", "application/json")
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code
	}
	refused := func(s int) bool { return s == http.StatusUnauthorized || s == http.StatusForbidden }

	switch e.Kind {
	case catalog.Proxied:
		return
	case catalog.Public:
		if s := do(""); refused(s) {
			t.Errorf("public route answered %d without a token", s)
		}
	case catalog.API:
		if s := do(""); s != http.StatusUnauthorized {
			t.Errorf("without a token: %d, want 401", s)
		}
		none := Token(t)
		Login(t, rdb, none, walkUser)
		if s := do(none); s != http.StatusForbidden {
			t.Errorf("with a session holding no access: %d, want 403 (is the route behind Require(%q)?)", s, e.Code)
		}
		only := Token(t)
		Login(t, rdb, only, walkUser, e.Code)
		if s := do(only); refused(s) {
			t.Errorf("with a session holding only %s: %d, want neither 401 nor 403 (is it the route's code?)", e.Code, s)
		}
	default:
		t.Errorf("entry %s has kind %s, which no route may have", e.Code, e.Kind)
	}
}
