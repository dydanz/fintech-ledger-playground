package service_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"fintech-ledger-playground/internal/iam/store"
	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/repository"
	"fintech-ledger-playground/internal/service"
)

// fakeSuperAdmins answers as told and records the bootstrap it was given.
type fakeSuperAdmins struct {
	exists, userExists bool
	existsErr, userErr error
	bootErr            error
	got                *store.Bootstrap
}

func (f *fakeSuperAdmins) SuperAdminExists(context.Context) (bool, error) {
	return f.exists, f.existsErr
}
func (f *fakeSuperAdmins) UserExists(_ context.Context, email string) (bool, error) {
	return f.userExists, f.userErr
}
func (f *fakeSuperAdmins) BootstrapSuperAdmin(_ context.Context, b store.Bootstrap) (store.BootstrapResult, error) {
	f.got = &b
	res := store.BootstrapResult{UserID: "00000000-0000-4000-8000-000000000001", Created: b.PasswordHash != ""}
	if f.bootErr != nil && !errors.Is(f.bootErr, store.ErrCacheStale) {
		return store.BootstrapResult{}, f.bootErr
	}
	return res, f.bootErr
}

func bootstrapEvent(t *testing.T, buf *bytes.Buffer) map[string]any {
	t.Helper()
	var found []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil && m["event"] == "iam.bootstrap" {
			found = append(found, m)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d iam.bootstrap events, want 1:\n%s", len(found), buf)
	}
	return found[0]
}

// Bootstrapping the first super admin is an authorization change (C1): one
// iam.bootstrap event per run, for every outcome, never the email or
// password. The password is asked for only when the user is new.
func TestBootstrapSuperAdminEvents(t *testing.T) {
	const (
		email  = "Root@Example.com"
		by     = "dandi"
		reason = "first super admin, for testing"
		pw     = "a-good-password"
	)
	prompt := func(s string, err error) func() (string, error) { return func() (string, error) { return s, err } }
	cases := []struct {
		name                    string
		store                   *fakeSuperAdmins
		email, by, reason       string
		password                func() (string, error)
		level, outcome, reason_ string
		asked, stored           bool
		wantErr                 error
	}{
		{"new user", &fakeSuperAdmins{}, email, by, reason, prompt(pw, nil), "info", "success", "", true, true, nil},
		{"existing user", &fakeSuperAdmins{userExists: true}, email, by, reason, prompt("", errors.New("must not be asked")), "info", "success", "", false, true, nil},
		{"already has one", &fakeSuperAdmins{exists: true}, email, by, reason, prompt(pw, nil), "warn", "denied", "already_exists", false, false, store.ErrSuperAdminExists},
		{"race: one appeared", &fakeSuperAdmins{bootErr: store.ErrSuperAdminExists}, email, by, reason, prompt(pw, nil), "warn", "denied", "already_exists", true, true, store.ErrSuperAdminExists},
		{"race: email taken", &fakeSuperAdmins{bootErr: repository.ErrEmailTaken}, email, by, reason, prompt(pw, nil), "warn", "denied", "email_taken", true, true, repository.ErrEmailTaken},
		{"bad email", &fakeSuperAdmins{}, "not-an-email", by, reason, prompt(pw, nil), "warn", "denied", "invalid_input", false, false, nil},
		{"no by", &fakeSuperAdmins{}, email, "  ", reason, prompt(pw, nil), "warn", "denied", "invalid_input", false, false, nil},
		{"short reason", &fakeSuperAdmins{}, email, by, "testing", prompt(pw, nil), "warn", "denied", "invalid_input", false, false, nil},
		{"long reason", &fakeSuperAdmins{}, email, by, strings.Repeat("r", 501), prompt(pw, nil), "warn", "denied", "invalid_input", false, false, nil},
		{"short password", &fakeSuperAdmins{}, email, by, reason, prompt("short", nil), "warn", "denied", "invalid_input", true, false, nil},
		{"long password", &fakeSuperAdmins{}, email, by, reason, prompt(strings.Repeat("p", 73), nil), "warn", "denied", "invalid_input", true, false, nil},
		{"passwords differ", &fakeSuperAdmins{}, email, by, reason, prompt("", &service.ValidationError{Msg: "the passwords don't match"}), "warn", "denied", "invalid_input", true, false, nil},
		{"prompt failed", &fakeSuperAdmins{}, email, by, reason, prompt("", errors.New("stdin closed")), "error", "failure", "prompt_failed", true, false, nil},
		{"pg down: check", &fakeSuperAdmins{existsErr: errors.New("pg down")}, email, by, reason, prompt(pw, nil), "error", "failure", "pg_error", false, false, nil},
		{"pg down: user", &fakeSuperAdmins{userErr: errors.New("pg down")}, email, by, reason, prompt(pw, nil), "error", "failure", "pg_error", false, false, nil},
		{"pg down: write", &fakeSuperAdmins{bootErr: errors.New("pg down")}, email, by, reason, prompt(pw, nil), "error", "failure", "pg_error", true, true, nil},
		{"cache stale", &fakeSuperAdmins{bootErr: fmt.Errorf("%w: redis down", store.ErrCacheStale)}, email, by, reason, prompt(pw, nil), "error", "partial", "cache_stale", true, true, store.ErrCacheStale},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			buf := &bytes.Buffer{}
			ctx := logger.WithContext(context.Background(), logger.New(buf, slog.LevelDebug, "iam-api"))
			asked := false
			ask := func() (string, error) { asked = true; return c.password() }
			res, err := service.NewSuperAdminService(c.store, bcrypt.MinCost).Bootstrap(ctx, c.email, c.by, c.reason, ask)
			if asked != c.asked {
				t.Errorf("password asked = %v, want %v", asked, c.asked)
			}
			if (c.store.got != nil) != c.stored {
				t.Fatalf("store called = %v, want %v", c.store.got != nil, c.stored)
			}
			ev := bootstrapEvent(t, buf)
			if ev["level"] != c.level || ev["outcome"] != c.outcome || (c.reason_ != "" && ev["reason"] != c.reason_) {
				t.Fatalf("event = %v, want %s/%s/%s", ev, c.level, c.outcome, c.reason_)
			}
			if strings.Contains(strings.ToLower(buf.String()), "example.com") || strings.Contains(buf.String(), pw) {
				t.Fatalf("the email or password is in the log:\n%s", buf)
			}
			switch {
			case c.outcome == "success":
				if err != nil || res.UserID == "" || ev["user_id"] != res.UserID || ev["created"] != c.asked {
					t.Fatalf("success: res %+v, err %v, event %v", res, err, ev)
				}
			case c.wantErr != nil:
				if !errors.Is(err, c.wantErr) {
					t.Fatalf("err = %v, want %v", err, c.wantErr)
				}
			case c.reason_ == "invalid_input":
				var v *service.ValidationError
				if !errors.As(err, &v) {
					t.Fatalf("err = %v, want a ValidationError", err)
				}
			default:
				if err == nil {
					t.Fatal("err = nil")
				}
			}
			if c.stored && c.store.got != nil {
				b := c.store.got
				if b.Email != "root@example.com" || b.By != by || b.Reason != reason {
					t.Fatalf("bootstrap = %+v: email normalised, by and reason as given", b)
				}
				if c.asked != (b.PasswordHash != "") {
					t.Fatalf("password hash given = %v, want %v (only for a new user)", b.PasswordHash != "", c.asked)
				}
				if c.asked && bcrypt.CompareHashAndPassword([]byte(b.PasswordHash), []byte(pw)) != nil {
					t.Fatal("the hash isn't the password's bcrypt")
				}
			}
		})
	}
}
