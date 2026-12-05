package catalog_test

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"fintech-ledger-playground/internal/iam/catalog"
)

func TestCatalogValid(t *testing.T) {
	if err := catalog.Validate(catalog.All()); err != nil {
		t.Fatal(err)
	}
}

func TestValidateRejects(t *testing.T) {
	api := func(code, method, path string, roles ...string) catalog.Entry {
		return catalog.Entry{Code: code, Kind: catalog.API, Service: "ledger-api", Method: method, Path: path, Roles: roles}
	}
	page := func(code, path string, needs []string, roles ...string) catalog.Entry {
		return catalog.Entry{Code: code, Kind: catalog.Page, Service: catalog.Web, Path: path, Needs: needs, Roles: roles}
	}
	cases := map[string][]catalog.Entry{
		"duplicate code":       {api("a.read", "GET", "/a"), api("a.read", "GET", "/b")},
		"duplicate route":      {api("a.read", "GET", "/a"), api("a.again", "GET", "/a")},
		"malformed code":       {api("A.Read", "GET", "/a")},
		"code without a dot":   {api("read", "GET", "/a")},
		"api without a method": {api("a.read", "", "/a")},
		"unknown method":       {api("a.read", "FETCH", "/a")},
		"page with a method":   {{Code: "page.x", Kind: catalog.Page, Service: catalog.Web, Method: "GET", Path: "/x"}},
		"page needs missing":   {page("page.x", "/x", []string{"a.read"})},
		"page needs a page":    {page("page.y", "/y", nil), page("page.x", "/x", []string{"page.y"})},
		"page needs nothing":   {page("page.x", "/x", nil)},
		"unknown role":         {api("a.read", "GET", "/a", "wizard")},
		"super-admin listed":   {api("a.read", "GET", "/a", "super-admin")},
		"public with roles":    {{Code: "auth.x", Kind: catalog.Public, Service: "iam-api", Method: "POST", Path: "/x", Roles: []string{"customer"}}},
		"unknown kind":         {{Code: "a.read", Kind: "menu", Service: "ledger-api", Method: "GET", Path: "/a"}},
		"no path":              {api("a.read", "GET", "")},
	}
	for name, entries := range cases {
		if err := catalog.Validate(entries); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A role that grants a page also grants the APIs the page calls, so nobody
// gets a page that only shows errors (TRD §6.3).
func TestPageNeedsGrantedTogether(t *testing.T) {
	for _, p := range catalog.All() {
		if p.Kind != catalog.Page {
			continue
		}
		for _, need := range p.Needs {
			e, ok := catalog.Lookup(need)
			if !ok {
				t.Fatalf("%s needs unknown %s", p.Code, need)
			}
			for _, r := range p.Roles {
				if !slices.Contains(e.Roles, r) {
					t.Errorf("%s grants role %s, but its API %s doesn't", p.Code, r, need)
				}
			}
		}
	}
}

// Every console route in web/src/App.tsx has a page entry, and no page
// entry names a route that doesn't exist.
func TestWebRoutesHavePages(t *testing.T) {
	src, err := os.ReadFile("../../../web/src/App.tsx")
	if err != nil {
		t.Fatal(err)
	}
	var routes []string
	for _, m := range regexp.MustCompile(`<Route\s+(index|path="([^"]*)")`).FindAllStringSubmatch(string(src), -1) {
		switch {
		case m[1] == "index":
			routes = append(routes, "/")
		case m[2] == "*":
			routes = append(routes, "*")
		default:
			routes = append(routes, "/"+strings.TrimPrefix(m[2], "/"))
		}
	}
	if len(routes) < 5 {
		t.Fatalf("found only %d routes in App.tsx; the regexp no longer matches", len(routes))
	}
	var pages []string
	for _, e := range catalog.ForService(catalog.Web) {
		pages = append(pages, e.Path)
	}
	slices.Sort(routes)
	slices.Sort(pages)
	if !slices.Equal(routes, pages) {
		t.Fatalf("App.tsx routes %v\ncatalog web entries %v", routes, pages)
	}
}

func TestLookupAndForService(t *testing.T) {
	e, ok := catalog.Lookup("ledger.my_account.read")
	if !ok || e.Service != "ledger-api" || e.Method != "GET" || e.Path != "/api/v1/ledger/account" || e.Kind != catalog.API {
		t.Fatalf("Lookup(ledger.my_account.read) = %+v, %v", e, ok)
	}
	if _, ok := catalog.Lookup("nope.nope"); ok {
		t.Fatal("Lookup found an unknown code")
	}
	for _, svc := range []string{"iam-api", "ledger-api", "console", catalog.Web} {
		for _, e := range catalog.ForService(svc) {
			if e.Service != svc {
				t.Fatalf("ForService(%s) returned %s from %s", svc, e.Code, e.Service)
			}
		}
		if len(catalog.ForService(svc)) == 0 {
			t.Errorf("no entries for %s", svc)
		}
	}
}
