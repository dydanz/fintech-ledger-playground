// Package service contains the authentication and profile business logic.
package service

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"

	"fintech-ledger-playground/internal/iam/audit"
	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/repository"
	"fintech-ledger-playground/internal/token"
)

// TokenTTL is the fixed (absolute) validity window of an access token
// (spec/2026-12-05 TRD - IAM §5.2). The idle timeout is session.IdleTimeout.
const TokenTTL = 6 * time.Hour

const (
	minPasswordLen = 8
	maxPasswordLen = 72 // bcrypt ignores bytes beyond 72
	maxUserAgent   = 512
)

var (
	ErrInvalidCredentials = errors.New("invalid email or password")
	ErrEmailTaken         = repository.ErrEmailTaken
	// ErrWrongPassword is a wrong current password on a password change. The
	// caller's token is valid, so it maps to 403, not 401.
	ErrWrongPassword = errors.New("current password is incorrect")
	// ErrSessionStore wraps a session store failure the caller can retry.
	ErrSessionStore = errors.New("session store unavailable")
	// ErrTooManyAttempts: the client address has too many failed logins in
	// the window (IAM phase H). Returned as a *TooManyAttemptsError.
	ErrTooManyAttempts = errors.New("too many failed logins from this address")
)

// TooManyAttemptsError is ErrTooManyAttempts with the time left in the
// address's window, for Retry-After.
type TooManyAttemptsError struct{ RetryAfter time.Duration }

func (e *TooManyAttemptsError) Error() string        { return ErrTooManyAttempts.Error() }
func (e *TooManyAttemptsError) Is(target error) bool { return target == ErrTooManyAttempts }

// ValidationError is returned for bad client input.
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }

type UserStore interface {
	GetByEmail(ctx context.Context, email string) (repository.User, error)
	GetByID(ctx context.Context, id string) (repository.User, error)
	UpdateProfile(ctx context.Context, id string, p repository.ProfileUpdate) (repository.User, error)
}

type TokenHistory interface {
	Revoke(ctx context.Context, tokenHash string) (bool, error)
	RevokeAllForUser(ctx context.Context, userID string) (int64, error)
}

// Recorder writes each AuthN change together with its audit row, in one
// transaction (iam/store; TRD §5.3, §8).
type Recorder interface {
	// Register creates the user in the customers group and appends e, with
	// the new user as e's actor and target.
	Register(ctx context.Context, email, passwordHash string, e audit.Event) (repository.User, error)
	Login(ctx context.Context, rec repository.TokenRecord, e audit.Event) error
	Logout(ctx context.Context, tokenHash string, e audit.Event) (revoked bool, err error)
	SetPassword(ctx context.Context, userID, passwordHash string, e audit.Event) error
	Append(ctx context.Context, e audit.Event) error
}

// AccessBuilder builds the user's Redis access set at login
// (access.LoginBuilder), to live at least ttl.
type AccessBuilder interface {
	BuildAtLogin(ctx context.Context, userID string, ttl time.Duration) error
}

// Lockout counts failed logins (session.Lockout).
type Lockout interface {
	Locked(ctx context.Context, userID string) (bool, error)
	Fail(ctx context.Context, userID string) (count int, err error)
	Reset(ctx context.Context, userID string) error
}

// IPLimiter counts failed logins per client address (session.IPLimit).
// An address that doesn't parse is neither limited nor counted.
type IPLimiter interface {
	Limited(ctx context.Context, addr string) (limited bool, failures int, retryAfter time.Duration, err error)
	Fail(ctx context.Context, addr string) (count int, err error)
}

// LockoutFailures and lockoutWindow mirror session.LockoutFailures and
// session.LockoutWindow (TRD Q9), which do the counting.
const (
	LockoutFailures = 5
	lockoutWindow   = 15 * time.Minute
)

// RequestMeta is the caller's address, user agent and request id, for the
// audit rows. The HTTP handlers put it on the context (WithRequestMeta).
type RequestMeta struct {
	ClientIP, UserAgent, RequestID string
}

type requestMetaKey struct{}

func WithRequestMeta(ctx context.Context, m RequestMeta) context.Context {
	return context.WithValue(ctx, requestMetaKey{}, m)
}

func requestMeta(ctx context.Context) RequestMeta {
	m, _ := ctx.Value(requestMetaKey{}).(RequestMeta)
	return m
}

// auditEvent starts an audit event about a user, with the request's metadata.
// actor is that user, or nil for an anonymous caller (a failed login).
func auditEvent(ctx context.Context, action, userID string, actor *string) audit.Event {
	m := requestMeta(ctx)
	e := audit.Event{ActorKind: audit.ActorAnonymous, Action: action, TargetType: "user", TargetID: userID,
		UserAgent: truncate(m.UserAgent, maxUserAgent), RequestID: m.RequestID}
	if len(e.RequestID) > 100 {
		e.RequestID = ""
	}
	if ip, err := netip.ParseAddr(m.ClientIP); err == nil {
		e.ActorIP = ip.Unmap().String()
	}
	if actor != nil {
		e.ActorKind, e.ActorUserID = audit.ActorUser, actor
	}
	return e
}

type SessionStore interface {
	Create(ctx context.Context, tokenHash, userID string, ttl time.Duration) error
	Delete(ctx context.Context, tokenHash string) (bool, error)
	RevokeAll(ctx context.Context, userID string) (int, error)
}

type AuthService struct {
	users      UserStore
	history    TokenHistory
	sessions   SessionStore
	lockout    Lockout
	ipLimit    IPLimiter // nil: no per-address limit
	rec        Recorder
	access     AccessBuilder
	bcryptCost int
	ttl        time.Duration
	dummyHash  []byte
	compare    func(hash, password []byte) error
	now        func() time.Time
}

func NewAuthService(users UserStore, history TokenHistory, sessions SessionStore, lockout Lockout, rec Recorder,
	access AccessBuilder, bcryptCost int) (*AuthService, error) {
	// Compared against when the email is unknown, so a login for a missing
	// account costs the same as one with a wrong password (no user enumeration
	// via timing).
	dummy, err := bcrypt.GenerateFromPassword([]byte("dummy-password-for-timing"), bcryptCost)
	if err != nil {
		return nil, fmt.Errorf("init dummy hash: %w", err)
	}
	return &AuthService{
		users:      users,
		history:    history,
		sessions:   sessions,
		lockout:    lockout,
		rec:        rec,
		access:     access,
		bcryptCost: bcryptCost,
		ttl:        TokenTTL,
		dummyHash:  dummy,
		compare:    bcrypt.CompareHashAndPassword,
		now:        time.Now,
	}, nil
}

func normalizeEmail(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

func validatePassword(pw string) error {
	if utf8.RuneCountInString(pw) < minPasswordLen {
		return &ValidationError{Msg: fmt.Sprintf("password must be at least %d characters", minPasswordLen)}
	}
	if len(pw) > maxPasswordLen {
		return &ValidationError{Msg: fmt.Sprintf("password must be at most %d bytes", maxPasswordLen)}
	}
	return nil
}

// Register creates the user, in the customers group, and the user.registered
// audit row, in one transaction.
func (s *AuthService) Register(ctx context.Context, email, password string) (repository.User, error) {
	const event = "auth.register"
	log := logger.FromContext(ctx)
	if err := validatePassword(password); err != nil {
		log.WarnContext(ctx, "registration refused", "event", event, "outcome", "denied", "reason", "invalid_input")
		return repository.User{}, err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), s.bcryptCost)
	if err != nil {
		log.ErrorContext(ctx, "registration failed", "event", event, "outcome", "failure", "reason", "hash_failed", "error", err)
		return repository.User{}, fmt.Errorf("hash password: %w", err)
	}
	// The recorder fills in the new user as actor and target.
	u, err := s.rec.Register(ctx, normalizeEmail(email), string(hash), auditEvent(ctx, "user.registered", "", nil))
	switch {
	case errors.Is(err, ErrEmailTaken):
		log.WarnContext(ctx, "registration refused", "event", event, "outcome", "denied", "reason", "email_taken")
		return repository.User{}, err
	case err != nil:
		log.ErrorContext(ctx, "registration failed", "event", event, "outcome", "failure", "reason", "pg_error", "error", err)
		return repository.User{}, err
	}
	log.InfoContext(ctx, "user registered", "event", event, "outcome", "success", "user_id", u.ID)
	return u, nil
}

type LoginInput struct {
	Email    string
	Password string
}

type LoginResult struct {
	Token     string
	UserID    string
	ExpiresAt time.Time
	ExpiresIn time.Duration
}

// SetIPLimiter turns on the per-address limit on failed logins (IAM phase
// H); nil turns it off. Call it before serving.
func (s *AuthService) SetIPLimiter(l IPLimiter) { s.ipLimit = l }

// Login verifies credentials and issues a token (TRD §5.3).
//
// First, before the user lookup and bcrypt, the client address's failed
// logins are checked (SetIPLimiter): an address at the limit gets a
// *TooManyAttemptsError, whatever the credentials. Every failure below
// (unknown email, wrong password, locked, disabled) counts against the
// address; a success doesn't. A Redis error on either fails the login closed
// (ErrSessionStore), as the lockout does.
//
// A locked or disabled account gets the same ErrInvalidCredentials as a
// wrong password, and the bcrypt compare runs in every case (against a
// dummy hash for an unknown email), so neither the answer nor its timing
// tells them apart. A wrong password counts towards the lockout and is
// audited (auth.login_failed, and auth.locked at the LockoutFailures-th); an
// attempt on a locked account is only logged, so a locked account can't
// flood the audit log. If the failure count can't be read or written, the
// login is refused: lockout never silently switches off.
//
// On success the history row and the auth.login audit row commit together,
// then the user's access set is built, then the Redis session is created:
// no usable token can exist without an audit record or an access set.
func (s *AuthService) Login(ctx context.Context, in LoginInput) (LoginResult, error) {
	const ev = "auth.login"
	log := logger.FromContext(ctx)
	failed := func(reason string, err error, attrs ...any) {
		log.ErrorContext(ctx, "login failed", append([]any{"event", ev, "outcome", "failure", "reason", reason, "error", err}, attrs...)...)
	}
	denied := func(reason string, attrs ...any) {
		log.WarnContext(ctx, "login failed", append([]any{"event", ev, "outcome", "denied", "reason", reason}, attrs...)...)
	}

	addr := requestMeta(ctx).ClientIP
	if s.ipLimit != nil {
		limited, n, retry, err := s.ipLimit.Limited(ctx, addr)
		if err != nil {
			failed("session_store_error", err)
			return LoginResult{}, errors.Join(ErrSessionStore, err)
		}
		if limited {
			denied("ip_limited", "failures", n)
			return LoginResult{}, &TooManyAttemptsError{RetryAfter: retry}
		}
	}
	// ipFailed counts a failed login against the address; on a Redis error
	// it logs the failure in place of the denial the caller would log.
	ipFailed := func(attrs ...any) error {
		if s.ipLimit == nil {
			return nil
		}
		if _, err := s.ipLimit.Fail(ctx, addr); err != nil {
			failed("session_store_error", err, attrs...)
			return errors.Join(ErrSessionStore, err)
		}
		return nil
	}

	u, err := s.users.GetByEmail(ctx, normalizeEmail(in.Email))
	switch {
	case errors.Is(err, repository.ErrNotFound):
		_ = s.compare(s.dummyHash, []byte(in.Password))
		if err := ipFailed(); err != nil {
			return LoginResult{}, err
		}
		denied("unknown_email")
		return LoginResult{}, ErrInvalidCredentials
	case err != nil:
		failed("pg_error", err)
		return LoginResult{}, err
	}
	locked, err := s.lockout.Locked(ctx, u.ID)
	if err != nil {
		failed("session_store_error", err, "user_id", u.ID)
		return LoginResult{}, errors.Join(ErrSessionStore, err)
	}
	pwErr := s.compare([]byte(u.PasswordHash), []byte(in.Password))
	switch {
	case locked:
		if err := ipFailed("user_id", u.ID); err != nil {
			return LoginResult{}, err
		}
		denied("locked", "user_id", u.ID)
		return LoginResult{}, ErrInvalidCredentials
	case pwErr != nil:
		if err := ipFailed("user_id", u.ID); err != nil {
			return LoginResult{}, err
		}
		return LoginResult{}, s.badPassword(ctx, u.ID)
	case u.Status != "active":
		e := auditEvent(ctx, "auth.login_failed", u.ID, nil)
		e.After = map[string]any{"reason": "disabled"}
		if err := s.rec.Append(ctx, e); err != nil {
			failed("pg_error", err, "user_id", u.ID)
			return LoginResult{}, err
		}
		if err := ipFailed("user_id", u.ID); err != nil {
			return LoginResult{}, err
		}
		denied("disabled", "user_id", u.ID)
		return LoginResult{}, ErrInvalidCredentials
	}

	raw, err := token.Generate()
	if err != nil {
		failed("token_error", err, "user_id", u.ID)
		return LoginResult{}, err
	}
	hash := token.Hash(raw)
	expiresAt := s.now().Add(s.ttl)

	m := requestMeta(ctx)
	ip, _ := netip.ParseAddr(m.ClientIP)
	e := auditEvent(ctx, ev, u.ID, &u.ID)
	e.After = map[string]any{"expires_at": expiresAt.UTC().Format(time.RFC3339)}
	if err := s.rec.Login(ctx, repository.TokenRecord{
		UserID:    u.ID,
		TokenHash: hash,
		LoginIP:   ip.Unmap(),
		UserAgent: truncate(m.UserAgent, maxUserAgent),
		ExpiresAt: expiresAt,
	}, e); err != nil {
		failed("pg_error", err, "user_id", u.ID)
		return LoginResult{}, err
	}

	// The access set first, so the session never exists without it (the
	// guard would answer 403 to everything).
	if err := s.access.BuildAtLogin(ctx, u.ID, s.ttl); err != nil {
		failed("access_error", err, "user_id", u.ID)
		s.revokeOrphan(ctx, hash, u.ID)
		return LoginResult{}, err
	}
	if err := s.sessions.Create(ctx, hash, u.ID, s.ttl); err != nil {
		failed("session_store_error", err, "user_id", u.ID)
		s.revokeOrphan(ctx, hash, u.ID)
		return LoginResult{}, err
	}

	if err := s.lockout.Reset(ctx, u.ID); err != nil {
		// The login stands; earlier failures still count until they expire.
		log.WarnContext(ctx, "failed login count not reset", "event", "dependency.call", "outcome", "failure", "reason", callReason(err),
			"dependency", "redis", "operation", "lockout_reset", "error", err, "user_id", u.ID)
	}
	log.InfoContext(ctx, "login succeeded", "event", ev, "outcome", "success", "user_id", u.ID)
	return LoginResult{Token: raw, UserID: u.ID, ExpiresAt: expiresAt, ExpiresIn: s.ttl}, nil
}

// revokeOrphan marks the history row of a token that was never handed out
// as revoked, so the trail doesn't show a live session that never existed.
// The auth.login audit row stays: the login did pass the password check.
func (s *AuthService) revokeOrphan(ctx context.Context, hash, userID string) {
	log := logger.FromContext(ctx)
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if _, err := s.history.Revoke(cctx, hash); err != nil {
		log.ErrorContext(ctx, "failed to revoke orphaned audit record", "event", "audit.revoke", "outcome", "partial",
			"reason", "orphan_compensation_failed", "error", err, "user_id", userID, "token_hash", hash)
		return
	}
	log.InfoContext(ctx, "orphaned audit record revoked", "event", "audit.revoke", "outcome", "success", "user_id", userID)
}

// badPassword counts and audits a wrong password for a known user, and
// returns the error the login answers with.
func (s *AuthService) badPassword(ctx context.Context, userID string) error {
	const ev = "auth.login"
	log := logger.FromContext(ctx)
	n, err := s.lockout.Fail(ctx, userID)
	if err != nil {
		log.ErrorContext(ctx, "login failed", "event", ev, "outcome", "failure", "reason", "session_store_error", "error", err, "user_id", userID)
		return errors.Join(ErrSessionStore, err)
	}
	e := auditEvent(ctx, "auth.login_failed", userID, nil)
	e.After = map[string]any{"reason": "bad_password", "failures": n}
	err = s.rec.Append(ctx, e)
	if err == nil && n == LockoutFailures {
		e = auditEvent(ctx, "auth.locked", userID, nil)
		e.After = map[string]any{"failures": n, "locked_for_s": int(lockoutWindow.Seconds())}
		err = s.rec.Append(ctx, e)
	}
	if err != nil {
		log.ErrorContext(ctx, "login failed", "event", ev, "outcome", "failure", "reason", "pg_error", "error", err, "user_id", userID)
		return err
	}
	log.WarnContext(ctx, "login failed", "event", ev, "outcome", "denied", "reason", "bad_password", "user_id", userID, "failures", n)
	return ErrInvalidCredentials
}

// Logout invalidates the session in Redis first (that is what makes the
// token unusable), then stamps revoked_at in the history and appends the
// auth.logout audit row, in one transaction. If that fails the token is
// already dead, so the failure is logged for reconciliation rather than
// surfaced to the client.
func (s *AuthService) Logout(ctx context.Context, tokenHash, userID string) error {
	const event = "auth.logout"
	// The Auth middleware already put user_id on the request's logger.
	log := logger.FromContext(ctx)

	if _, err := s.sessions.Delete(ctx, tokenHash); err != nil {
		log.ErrorContext(ctx, "logout failed", "event", event, "outcome", "failure", "reason", "session_store_error", "error", err)
		return err
	}
	log.InfoContext(ctx, "logout succeeded", "event", event, "outcome", "success")

	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	revoked, err := s.rec.Logout(cctx, tokenHash, auditEvent(ctx, "auth.logout", userID, &userID))
	switch {
	case err != nil:
		log.ErrorContext(ctx, "session deleted but audit revoke failed", "event", "audit.revoke", "outcome", "partial",
			"reason", "pg_update_failed", "error", err, "token_hash", tokenHash)
	case !revoked:
		log.WarnContext(ctx, "no open audit record for token", "event", "audit.revoke", "outcome", "failure", "reason", "no_open_record")
	default:
		log.InfoContext(ctx, "audit record revoked", "event", "audit.revoke", "outcome", "success")
	}
	return nil
}

// ChangePassword replaces the user's password and ends every session of the
// user, including the one making the request, so the caller logs in again.
//
// Order matters. The new hash is computed first (bcrypt is the slow step),
// then the sessions are ended, then the hash is written. If the sessions
// can't be ended, the password stays as it was: a new password with the old
// sessions still alive would defeat the point. If the hash write fails after
// that, the user is logged out with the old password still valid, which is
// safe. Sessions created before the per-user index existed aren't in it and
// expire on their own within TokenTTL.
//
// The hash, password_changed_at and the user.password_changed audit row
// commit together. It emits one auth.password_change event (C1).
func (s *AuthService) ChangePassword(ctx context.Context, userID, current, next string) error {
	log := logger.FromContext(ctx)
	const event = "auth.password_change"

	u, err := s.users.GetByID(ctx, userID)
	if err != nil {
		log.ErrorContext(ctx, "password change failed", "event", event, "outcome", "failure", "reason", "pg_error", "error", err)
		return err
	}
	if err := s.compare([]byte(u.PasswordHash), []byte(current)); err != nil {
		log.WarnContext(ctx, "password change refused", "event", event, "outcome", "denied", "reason", "bad_password")
		return ErrWrongPassword
	}
	if err := validatePassword(next); err != nil {
		log.WarnContext(ctx, "password change refused", "event", event, "outcome", "denied", "reason", "invalid_input")
		return err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(next), s.bcryptCost)
	if err != nil {
		log.ErrorContext(ctx, "password change failed", "event", event, "outcome", "failure", "reason", "hash_failed", "error", err)
		return fmt.Errorf("hash password: %w", err)
	}

	ended, err := s.sessions.RevokeAll(ctx, userID)
	if err != nil {
		log.ErrorContext(ctx, "password change failed", "event", event, "outcome", "failure", "reason", "session_store_error", "error", err)
		return errors.Join(ErrSessionStore, err)
	}
	if err := s.rec.SetPassword(ctx, userID, string(hash), auditEvent(ctx, "user.password_changed", userID, &userID)); err != nil {
		log.ErrorContext(ctx, "password change failed", "event", event, "outcome", "failure", "reason", "pg_error", "error", err,
			"sessions_ended", ended)
		return err
	}

	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, err := s.history.RevokeAllForUser(cctx, userID); err != nil {
		log.ErrorContext(ctx, "password changed but audit revoke failed", "event", event, "outcome", "partial",
			"reason", "audit_revoke_failed", "error", err, "sessions_ended", ended)
		return nil
	}
	log.InfoContext(ctx, "password changed", "event", event, "outcome", "success", "sessions_ended", ended)
	return nil
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	s = s[:max]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}
