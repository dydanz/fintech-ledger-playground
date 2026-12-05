package session_test

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"fintech-ledger-playground/internal/session"
)

// Each session gets an idle key (TRD §5.2): the guard (M2.2) refuses a
// session whose idle key has expired.
func TestCreateSetsTheIdleKey(t *testing.T) {
	s, mr := newStore(t)
	if err := s.Create(context.Background(), "h1", "user-1", 6*time.Hour); err != nil {
		t.Fatal(err)
	}
	if got := mr.TTL(session.IdlePrefix + "h1"); got != session.IdleTimeout {
		t.Fatalf("idle key TTL = %v, want %v", got, session.IdleTimeout)
	}
	if got := mr.TTL(session.KeyPrefix + "h1"); got != 6*time.Hour {
		t.Fatalf("session TTL = %v, want 6h", got)
	}
}

func TestDeleteAndRevokeAllRemoveIdleKeys(t *testing.T) {
	s, mr := newStore(t)
	ctx := context.Background()
	for _, h := range []string{"h1", "h2", "h3"} {
		if err := s.Create(ctx, h, "user-1", time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Delete(ctx, "h1"); err != nil {
		t.Fatal(err)
	}
	if mr.Exists(session.IdlePrefix + "h1") {
		t.Fatal("Delete left the idle key")
	}
	if _, err := s.RevokeAll(ctx, "user-1"); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"h2", "h3"} {
		if mr.Exists(session.IdlePrefix + h) {
			t.Fatalf("RevokeAll left the idle key of %s", h)
		}
	}
}

func newLockout(t *testing.T) (*session.Lockout, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { rdb.Close() })
	return session.NewLockout(rdb), mr
}

// The 5th failure within 15 minutes locks the account for 15 minutes from
// that failure (TRD §5.2, Q9).
func TestLockoutAfterFiveFailures(t *testing.T) {
	l, mr := newLockout(t)
	ctx := context.Background()
	for i := 1; i <= 4; i++ {
		n, err := l.Fail(ctx, "u1")
		if err != nil || n != i {
			t.Fatalf("failure %d: n=%d err=%v", i, n, err)
		}
		if locked, _ := l.Locked(ctx, "u1"); locked {
			t.Fatalf("locked after %d failures", i)
		}
		mr.FastForward(2 * time.Minute)
	}
	if n, _ := l.Fail(ctx, "u1"); n != session.LockoutFailures {
		t.Fatalf("5th failure counted as %d", n)
	}
	if locked, _ := l.Locked(ctx, "u1"); !locked {
		t.Fatal("not locked after 5 failures")
	}
	// The lock runs 15 min from the 5th failure, though the first was 8 min earlier.
	mr.FastForward(session.LockoutWindow - time.Second)
	if locked, _ := l.Locked(ctx, "u1"); !locked {
		t.Fatal("unlocked before 15 min from the 5th failure")
	}
	mr.FastForward(2 * time.Second)
	if locked, _ := l.Locked(ctx, "u1"); locked {
		t.Fatal("still locked 15 min after the 5th failure")
	}
	if locked, _ := l.Locked(ctx, "u2"); locked {
		t.Fatal("another user is locked")
	}
}

func TestLockoutWindowAndReset(t *testing.T) {
	l, mr := newLockout(t)
	ctx := context.Background()
	for range 4 {
		_, _ = l.Fail(ctx, "u1")
	}
	// Failures older than the window are forgotten.
	mr.FastForward(session.LockoutWindow + time.Second)
	if n, _ := l.Fail(ctx, "u1"); n != 1 {
		t.Fatalf("count after the window = %d, want 1", n)
	}
	if err := l.Reset(ctx, "u1"); err != nil {
		t.Fatal(err)
	}
	if mr.Exists(session.LockoutPrefix + "u1") {
		t.Fatal("Reset left the counter")
	}
}
