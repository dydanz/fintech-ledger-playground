package admin_test

import (
	"errors"
	"testing"
	"time"

	"fintech-ledger-playground/internal/iam/audit"
)

// An expired membership is removed with the removal order (the user locked,
// Redis refreshed before the commit) and audited as group.member_expired by
// actor system; a live or permanent one stays.
func TestExpireMembershipsRemovesExpiredOnly(t *testing.T) {
	e := newEnv(t)
	past, future := time.Now().Add(-time.Second), time.Now().Add(time.Hour)
	e.st.state.members[[2]string{"g-auditors", userU}] = &past
	e.st.state.members[[2]string{"g-operations", adminB}] = &future

	removed, failed, err := e.svc.ExpireMemberships(e.ctx)
	if err != nil || removed != 1 || failed != 0 {
		t.Fatalf("ExpireMemberships = %d, %d, %v; want 1, 0, nil", removed, failed, err)
	}
	s := e.st.snapshot()
	if _, ok := s.members[[2]string{"g-auditors", userU}]; ok {
		t.Fatal("the expired membership is still there")
	}
	if _, ok := s.members[[2]string{"g-operations", adminB}]; !ok {
		t.Fatal("a live membership was removed")
	}
	if len(e.cache.locked) != 1 || e.cache.locked[0][0] != userU || len(e.cache.refreshed) != 1 || e.cache.refreshed[0][0] != userU {
		t.Fatalf("locked %v, refreshed %v; want the user locked and refreshed", e.cache.locked, e.cache.refreshed)
	}
	if len(s.audit) != 1 {
		t.Fatalf("%d audit rows, want 1", len(s.audit))
	}
	a := s.audit[0]
	if a.Action != "group.member_expired" || a.ActorKind != audit.ActorSystem || a.ActorUserID != nil || a.TargetID != userU ||
		len(a.Reason) < 10 {
		t.Fatalf("audit row = %+v, want group.member_expired by system with a reason", a)
	}
	ev := e.lastChange()
	wantEvent(t, ev, "info", "success", "")
	if ev["actor"] != "system" || ev["action"] != "group.member_expired" {
		t.Fatalf("iam.change = %v, want actor system", ev)
	}

	// Nothing left: a second run is a no-op.
	e.logs.Reset()
	if removed, failed, err := e.svc.ExpireMemberships(e.ctx); err != nil || removed != 0 || failed != 0 {
		t.Fatalf("second run = %d, %d, %v; want 0, 0, nil", removed, failed, err)
	}
}

// The last member of iam-admins still expires: the membership has ended,
// and keeping the row wouldn't give its access back.
func TestExpiryIgnoresLastAdmin(t *testing.T) {
	e := newEnv(t)
	past := time.Now().Add(-time.Minute)
	delete(e.st.state.members, [2]string{"g-iam-admins", adminA})
	e.st.state.members[[2]string{"g-iam-admins", adminB}] = &past
	if removed, _, err := e.svc.ExpireMemberships(e.ctx); err != nil || removed != 1 {
		t.Fatalf("removed %d, err %v; want 1, nil", removed, err)
	}
}

// If Redis can't be refreshed the membership stays (nothing committed), the
// failure is counted and logged, and the next run retries it.
func TestExpiryRedisFailureKeepsRow(t *testing.T) {
	e := newEnv(t)
	past := time.Now().Add(-time.Second)
	e.st.state.members[[2]string{"g-auditors", userU}] = &past
	e.cache.err = errors.New("redis down")
	removed, failed, err := e.svc.ExpireMemberships(e.ctx)
	if err != nil || removed != 0 || failed != 1 {
		t.Fatalf("ExpireMemberships = %d, %d, %v; want 0, 1, nil", removed, failed, err)
	}
	if _, ok := e.st.snapshot().members[[2]string{"g-auditors", userU}]; !ok || e.st.commits != 0 {
		t.Fatal("the membership was removed although Redis wasn't updated")
	}
	wantEvent(t, e.lastChange(), "error", "failure", "session_store_error")

	e.cache.err = nil
	e.logs.Reset()
	if removed, failed, _ := e.svc.ExpireMemberships(e.ctx); removed != 1 || failed != 0 {
		t.Fatalf("retry = %d removed, %d failed; want 1, 0", removed, failed)
	}
}

// The list failing is the call's error.
func TestExpiryListFailure(t *testing.T) {
	e := newEnv(t)
	e.st.failOn = "ExpiredMemberships"
	if _, _, err := e.svc.ExpireMemberships(e.ctx); !errors.Is(err, errPG) {
		t.Fatalf("err = %v, want the list error", err)
	}
}
