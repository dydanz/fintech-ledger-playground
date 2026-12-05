package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"fintech-ledger-playground/internal/iam/audit"
	"fintech-ledger-playground/internal/repository"
)

// The bcrypt compare runs on every login attempt, whatever the outcome
// (TRD §5.3): for unknown emails against the dummy hash, and for locked and
// disabled users too, so the response time doesn't say which case it was.

type oneUser struct {
	UserStore
	u repository.User
}

func (f oneUser) GetByEmail(_ context.Context, email string) (repository.User, error) {
	if email != f.u.Email {
		return repository.User{}, repository.ErrNotFound
	}
	return f.u, nil
}

type stubLockout struct{ locked bool }

func (l stubLockout) Locked(context.Context, string) (bool, error) { return l.locked, nil }
func (l stubLockout) Fail(context.Context, string) (int, error)    { return 1, nil }
func (l stubLockout) Reset(context.Context, string) error          { return nil }

type nopRecorder struct{ Recorder }

func (nopRecorder) Append(context.Context, audit.Event) error { return nil }

func TestLoginAlwaysRunsBcrypt(t *testing.T) {
	cases := map[string]struct {
		email, status string
		locked        bool
	}{
		"unknown email":  {email: "nobody@example.com", status: "active"},
		"locked":         {email: "u@example.com", status: "active", locked: true},
		"disabled":       {email: "u@example.com", status: "disabled"},
		"wrong password": {email: "u@example.com", status: "active"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			users := oneUser{u: repository.User{ID: "00000000-0000-4000-8000-000000000001", Email: "u@example.com",
				PasswordHash: "stored", Status: c.status}}
			s, err := NewAuthService(users, nil, nil, stubLockout{locked: c.locked}, nopRecorder{}, nil, 4)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			s.compare = func(hash, pw []byte) error {
				calls++
				if name == "wrong password" {
					return errors.New("mismatch")
				}
				return nil // the right password, for locked and disabled
			}
			s.now = func() time.Time { return time.Unix(0, 0) }
			if _, err := s.Login(context.Background(), LoginInput{Email: c.email, Password: "pw"}); !errors.Is(err, ErrInvalidCredentials) {
				t.Fatalf("err = %v, want ErrInvalidCredentials", err)
			}
			if calls != 1 {
				t.Fatalf("bcrypt compares = %d, want 1", calls)
			}
		})
	}
}
