package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"fintech-ledger-playground/internal/repository"
)

// IAM phase H, Task H3: an address at its limit is refused before the user
// lookup and the bcrypt compare (Review Focus 1).

type countingUsers struct {
	oneUser
	lookups int
}

func (f *countingUsers) GetByEmail(ctx context.Context, email string) (repository.User, error) {
	f.lookups++
	return f.oneUser.GetByEmail(ctx, email)
}

type stubIPLimit struct {
	limited bool
	retry   time.Duration
	fails   []string
}

func (l *stubIPLimit) Limited(context.Context, string) (bool, int, time.Duration, error) {
	return l.limited, 20, l.retry, nil
}
func (l *stubIPLimit) Fail(_ context.Context, addr string) (int, error) {
	l.fails = append(l.fails, addr)
	return len(l.fails), nil
}

func TestLoginIPLimitedSkipsLookupAndBcrypt(t *testing.T) {
	users := &countingUsers{oneUser: oneUser{u: repository.User{ID: "00000000-0000-4000-8000-000000000001",
		Email: "u@example.com", PasswordHash: "stored", Status: "active"}}}
	s, err := NewAuthService(users, nil, nil, stubLockout{}, nopRecorder{}, nil, 4)
	if err != nil {
		t.Fatal(err)
	}
	compares := 0
	s.compare = func(hash, pw []byte) error { compares++; return nil }
	s.SetIPLimiter(&stubIPLimit{limited: true, retry: 42 * time.Second})

	ctx := WithRequestMeta(context.Background(), RequestMeta{ClientIP: "198.51.100.9"})
	_, err = s.Login(ctx, LoginInput{Email: "u@example.com", Password: "right"})
	var tooMany *TooManyAttemptsError
	if !errors.As(err, &tooMany) || !errors.Is(err, ErrTooManyAttempts) || tooMany.RetryAfter != 42*time.Second {
		t.Fatalf("err = %v, want TooManyAttemptsError{42s}", err)
	}
	if users.lookups != 0 || compares != 0 {
		t.Fatalf("lookups %d, compares %d; want 0 and 0", users.lookups, compares)
	}
}

func TestLoginIPLimitCountsTheClientAddress(t *testing.T) {
	users := &countingUsers{oneUser: oneUser{u: repository.User{ID: "00000000-0000-4000-8000-000000000001",
		Email: "u@example.com", PasswordHash: "stored", Status: "active"}}}
	s, err := NewAuthService(users, nil, nil, stubLockout{}, nopRecorder{}, nil, 4)
	if err != nil {
		t.Fatal(err)
	}
	s.compare = func(hash, pw []byte) error { return errors.New("mismatch") }
	lim := &stubIPLimit{}
	s.SetIPLimiter(lim)
	ctx := WithRequestMeta(context.Background(), RequestMeta{ClientIP: "198.51.100.9"})
	if _, err := s.Login(ctx, LoginInput{Email: "u@example.com", Password: "wrong"}); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("err = %v", err)
	}
	if len(lim.fails) != 1 || lim.fails[0] != "198.51.100.9" {
		t.Fatalf("counted %v, want the client address once", lim.fails)
	}
}
