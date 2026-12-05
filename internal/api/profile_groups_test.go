package api_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
)

// The profile lists the codes of the user's groups (IAM M2.4): the console
// shows the ops screens to members of operations. users.role is gone, and
// so is the profile's role field.
func TestProfileHasGroups(t *testing.T) {
	h := newHarness(t)
	w := h.do("POST", "/api/v1/auth/register", "", map[string]string{"email": "groups@example.com", "password": "correct-horse"})
	if w.Code != http.StatusCreated {
		t.Fatalf("register: %d %s", w.Code, w.Body)
	}
	profile := func(w interface{ Bytes() []byte }) map[string]any {
		t.Helper()
		var p map[string]any
		if err := json.Unmarshal(w.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	groups := func(p map[string]any) []string {
		t.Helper()
		raw, ok := p["groups"].([]any)
		if !ok {
			t.Fatalf("groups = %#v, want a list; profile %v", p["groups"], p)
		}
		var out []string
		for _, g := range raw {
			out = append(out, g.(string))
		}
		return out
	}
	reg := profile(w.Body)
	if g := groups(reg); !slices.Equal(g, []string{"customers"}) {
		t.Fatalf("register: groups = %v, want [customers]", g)
	}
	if _, ok := reg["role"]; ok {
		t.Fatalf("register: the profile still has role: %v", reg)
	}

	res, tok := h.login("groups@example.com", "correct-horse")
	if res.code != http.StatusOK {
		t.Fatalf("login: %d %s", res.code, res.body)
	}
	var id string
	for k, u := range h.users.byID {
		if u.Email == "groups@example.com" {
			id = k
		}
	}
	h.users.setGroups(id, "customers", "operations")
	w = h.do("GET", "/api/v1/users/profile", tok, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("profile: %d %s", w.Code, w.Body)
	}
	p := profile(w.Body)
	if g := groups(p); !slices.Equal(g, []string{"customers", "operations"}) {
		t.Fatalf("profile: groups = %v, want [customers operations]", g)
	}
	if _, ok := p["role"]; ok {
		t.Fatalf("profile: still has role: %v", p)
	}

	// No memberships: an empty list, never null.
	h.users.setGroups(id)
	if g := groups(profile(h.do("PUT", "/api/v1/users/profile", tok, map[string]string{"bio": "x"}).Body)); len(g) != 0 {
		t.Fatalf("update: groups = %v, want []", g)
	}
}
