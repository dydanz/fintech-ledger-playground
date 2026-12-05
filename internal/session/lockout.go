package session

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// Login lockout (TRD §5.2, Q9): LockoutFailures failed logins within
// LockoutWindow lock the account until LockoutWindow after the last of them.
const (
	LockoutFailures = 5
	LockoutWindow   = 15 * time.Minute
	// LockoutPrefix namespaces the counters: iam:login_fail:<user_id>.
	LockoutPrefix = "iam:login_fail:"
)

// Lockout counts failed logins per user in Redis.
type Lockout struct {
	rdb redis.UniversalClient
}

func NewLockout(rdb redis.UniversalClient) *Lockout { return &Lockout{rdb: rdb} }

// KEYS[1] counter; ARGV[1] limit, ARGV[2] window in ms. The window starts
// at the first failure; the failure that reaches the limit restarts it, so
// the lock runs a full window from then. Failures past the limit don't
// extend it.
var failScript = redis.NewScript(`
local n = redis.call('INCR', KEYS[1])
if n == 1 or n == tonumber(ARGV[1]) then
  redis.call('PEXPIRE', KEYS[1], ARGV[2])
end
return n`)

// Fail records a failed login and returns the failures in the window.
func (l *Lockout) Fail(ctx context.Context, userID string) (int, error) {
	n, err := failScript.Run(ctx, l.rdb, []string{LockoutPrefix + userID}, LockoutFailures, LockoutWindow.Milliseconds()).Int()
	if err != nil {
		return 0, fmt.Errorf("redis lockout fail: %w", err)
	}
	return n, nil
}

// Locked reports whether the user has reached LockoutFailures.
func (l *Lockout) Locked(ctx context.Context, userID string) (bool, error) {
	n, err := l.rdb.Get(ctx, LockoutPrefix+userID).Int()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("redis lockout get: %w", err)
	}
	return n >= LockoutFailures, nil
}

// Reset clears the user's failures, after a successful login.
func (l *Lockout) Reset(ctx context.Context, userID string) error {
	if err := l.rdb.Del(ctx, LockoutPrefix+userID).Err(); err != nil {
		return fmt.Errorf("redis lockout reset: %w", err)
	}
	return nil
}
