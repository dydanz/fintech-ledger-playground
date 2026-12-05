package audit_test

import (
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/iam/audit"
)

func sampleRow() audit.Row {
	uid := "6f1c2a3b-4d5e-4f60-8a7b-9c0d1e2f3a4b"
	return audit.Row{
		OccurredAt:  time.Date(2026, 12, 5, 10, 30, 0, 123456000, time.UTC),
		ActorUserID: &uid,
		ActorKind:   audit.ActorUser,
		ActorIP:     "203.0.113.7",
		UserAgent:   "smoke/1.0",
		RequestID:   "req-1",
		Action:      "group.member_added",
		TargetType:  "user",
		TargetID:    "0b8f1c2d-0000-4000-8000-000000000001",
		Before:      nil,
		After:       map[string]any{"group": "operations", "expires_at": nil},
		Reason:      "on-call rotation, ticket OPS-12",
	}
}

func TestHashStable(t *testing.T) {
	r := sampleRow()
	h1, err := audit.Hash(audit.ZeroHash, r)
	if err != nil {
		t.Fatal(err)
	}
	h2, _ := audit.Hash(audit.ZeroHash, r)
	if h1 != h2 || len(h1) != 64 {
		t.Fatalf("hash not stable or not 64 hex: %q %q", h1, h2)
	}
	// The format is pinned: changing the canonical form breaks every
	// existing chain. The value is cross-checked with Python's hashlib in
	// the PR that introduced it.
	const golden = "615da2dcb2032cf834d9669d9b8c5cc6f3d7e016efefd4a390b7e78c34b0b157"
	if h1 != golden {
		t.Fatalf("hash = %s, want the golden %s", h1, golden)
	}

	mutations := map[string]func(*audit.Row){
		"occurred_at": func(r *audit.Row) { r.OccurredAt = r.OccurredAt.Add(time.Microsecond) },
		"actor":       func(r *audit.Row) { s := "6f1c2a3b-4d5e-4f60-8a7b-9c0d1e2f3a4c"; r.ActorUserID = &s },
		"actor_kind":  func(r *audit.Row) { r.ActorKind = audit.ActorCLI },
		"actor_ip":    func(r *audit.Row) { r.ActorIP = "203.0.113.8" },
		"user_agent":  func(r *audit.Row) { r.UserAgent = "smoke/1.1" },
		"request_id":  func(r *audit.Row) { r.RequestID = "req-2" },
		"action":      func(r *audit.Row) { r.Action = "group.member_removed" },
		"target_type": func(r *audit.Row) { r.TargetType = "group" },
		"target_id":   func(r *audit.Row) { r.TargetID = "x" },
		"before":      func(r *audit.Row) { r.Before = map[string]any{"group": "customers"} },
		"after":       func(r *audit.Row) { r.After = map[string]any{"group": "auditors", "expires_at": nil} },
		"reason":      func(r *audit.Row) { r.Reason = "on-call rotation, ticket OPS-13" },
	}
	for name, mutate := range mutations {
		m := sampleRow()
		mutate(&m)
		if h, _ := audit.Hash(audit.ZeroHash, m); h == h1 {
			t.Errorf("changing %s didn't change the hash", name)
		}
	}
	if h, _ := audit.Hash(strings.Repeat("1", 64), r); h == h1 {
		t.Error("changing prev_hash didn't change the hash")
	}
}

// The jsonb round trip mustn't change the hash: key order, whitespace and
// number formatting are normalised before hashing.
func TestHashIgnoresJSONFormatting(t *testing.T) {
	a := sampleRow()
	a.After = map[string]any{"b": 1, "a": []any{"x", 2.0}}
	b := sampleRow()
	b.After = map[string]any{"a": []any{"x", 2}, "b": 1.0}
	ha, _ := audit.Hash(audit.ZeroHash, a)
	hb, _ := audit.Hash(audit.ZeroHash, b)
	if ha != hb {
		t.Fatalf("same JSON value, different hashes: %s %s", ha, hb)
	}
}

func TestValidateRejectsSecrets(t *testing.T) {
	for _, key := range []string{"password", "password_hash", "token", "token_hash", "email"} {
		e := audit.Event{ActorKind: audit.ActorSystem, Action: "x.y", TargetType: "user", TargetID: "1",
			After: map[string]any{"profile": map[string]any{key: "v"}}}
		if err := e.Validate(); err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("%s nested in after: err = %v, want it refused", key, err)
		}
	}
	ok := audit.Event{ActorKind: audit.ActorSystem, Action: "catalog.synced", TargetType: "catalog", TargetID: "all",
		After: map[string]any{"added": []string{"a.b"}}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("a clean event refused: %v", err)
	}
}

func TestValidateActor(t *testing.T) {
	uid := "6f1c2a3b-4d5e-4f60-8a7b-9c0d1e2f3a4b"
	cases := map[string]audit.Event{
		"user without id":   {ActorKind: audit.ActorUser, Action: "x.y", TargetType: "t", TargetID: "1"},
		"system with id":    {ActorKind: audit.ActorSystem, ActorUserID: &uid, Action: "x.y", TargetType: "t", TargetID: "1"},
		"unknown kind":      {ActorKind: "robot", Action: "x.y", TargetType: "t", TargetID: "1"},
		"no action":         {ActorKind: audit.ActorSystem, TargetType: "t", TargetID: "1"},
		"no target":         {ActorKind: audit.ActorSystem, Action: "x.y"},
		"bad ip":            {ActorKind: audit.ActorSystem, ActorIP: "not-an-ip", Action: "x.y", TargetType: "t", TargetID: "1"},
		"reason over 500":   {ActorKind: audit.ActorSystem, Action: "x.y", TargetType: "t", TargetID: "1", Reason: strings.Repeat("r", 501)},
		"malformed user id": {ActorKind: audit.ActorUser, ActorUserID: ptr("nope"), Action: "x.y", TargetType: "t", TargetID: "1"},
		"anonymous with id": {ActorKind: audit.ActorAnonymous, ActorUserID: &uid, Action: "x.y", TargetType: "t", TargetID: "1"},
	}
	for name, e := range cases {
		if err := e.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A failed login has no authenticated actor (migration 011).
func TestValidateAnonymous(t *testing.T) {
	e := audit.Event{ActorKind: audit.ActorAnonymous, Action: "auth.login_failed", TargetType: "user", TargetID: "1"}
	if err := e.Validate(); err != nil {
		t.Fatal(err)
	}
}

func ptr(s string) *string { return &s }
