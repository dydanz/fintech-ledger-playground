package service

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"

	"fintech-ledger-playground/internal/iam/store"
	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/repository"
)

// SuperAdminStore is what bootstrapping needs (iam/store implements it).
type SuperAdminStore interface {
	SuperAdminExists(ctx context.Context) (bool, error)
	UserExists(ctx context.Context, email string) (bool, error)
	BootstrapSuperAdmin(ctx context.Context, b store.Bootstrap) (store.BootstrapResult, error)
}

// SuperAdminService makes the first super admin: `iam-api
// bootstrap-superadmin` (TRD §4.4). No API route reaches it.
type SuperAdminService struct {
	store      SuperAdminStore
	bcryptCost int
}

func NewSuperAdminService(st SuperAdminStore, bcryptCost int) *SuperAdminService {
	return &SuperAdminService{store: st, bcryptCost: bcryptCost}
}

// Bootstrap adds the user with this email to super-admins, registering
// them first if the email is new. password is called only then; it returns
// the typed password, or a *ValidationError (e.g. the two entries differ).
// by names the operator (1-100 characters), reason says why (10-500).
//
// It emits one iam.bootstrap event (C1), never with the email or password.
// Errors: *ValidationError, store.ErrSuperAdminExists,
// repository.ErrEmailTaken, or one wrapping store.ErrCacheStale, in which
// case the bootstrap stands and the result is set.
func (s *SuperAdminService) Bootstrap(ctx context.Context, email, by, reason string, password func() (string, error)) (store.BootstrapResult, error) {
	const event = "iam.bootstrap"
	log := logger.FromContext(ctx)
	denied := func(why string, err error) (store.BootstrapResult, error) {
		log.WarnContext(ctx, "super admin bootstrap refused", "event", event, "outcome", "denied", "reason", why)
		return store.BootstrapResult{}, err
	}
	failed := func(why string, err error) (store.BootstrapResult, error) {
		log.ErrorContext(ctx, "super admin bootstrap failed", "event", event, "outcome", "failure", "reason", why, "error", err)
		return store.BootstrapResult{}, err
	}

	email, by, reason = normalizeEmail(email), strings.TrimSpace(by), strings.TrimSpace(reason)
	if a, err := mail.ParseAddress(email); err != nil || a.Address != email || len(email) > 254 {
		return denied("invalid_input", &ValidationError{Msg: "--email must be an email address"})
	}
	if by == "" || utf8.RuneCountInString(by) > 100 {
		return denied("invalid_input", &ValidationError{Msg: "--by must name you, in 1-100 characters"})
	}
	if n := utf8.RuneCountInString(reason); n < 10 || n > 500 {
		return denied("invalid_input", &ValidationError{Msg: "--reason must be 10-500 characters"})
	}
	// Refuse before asking for a password that would go unused.
	switch exists, err := s.store.SuperAdminExists(ctx); {
	case err != nil:
		return failed("pg_error", err)
	case exists:
		return denied("already_exists", store.ErrSuperAdminExists)
	}
	exists, err := s.store.UserExists(ctx, email)
	if err != nil {
		return failed("pg_error", err)
	}

	b := store.Bootstrap{Email: email, By: by, Reason: reason}
	if !exists {
		pw, err := password()
		var v *ValidationError
		switch {
		case errors.As(err, &v):
			return denied("invalid_input", err)
		case err != nil:
			return failed("prompt_failed", fmt.Errorf("read the password: %w", err))
		}
		if err := validatePassword(pw); err != nil {
			return denied("invalid_input", err)
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(pw), s.bcryptCost)
		if err != nil {
			return failed("hash_failed", err)
		}
		b.PasswordHash = string(hash)
	}

	res, err := s.store.BootstrapSuperAdmin(ctx, b)
	switch {
	case errors.Is(err, store.ErrSuperAdminExists):
		return denied("already_exists", err)
	case errors.Is(err, repository.ErrEmailTaken):
		return denied("email_taken", err)
	case errors.Is(err, store.ErrCacheStale):
		log.ErrorContext(ctx, "super admin bootstrapped, access cache not refreshed", "event", event, "outcome", "partial",
			"reason", "cache_stale", "error", err, "user_id", res.UserID, "created", res.Created)
		return res, err
	case err != nil:
		return failed("pg_error", err)
	}
	log.InfoContext(ctx, "super admin bootstrapped", "event", event, "outcome", "success", "user_id", res.UserID, "created", res.Created)
	return res, nil
}
