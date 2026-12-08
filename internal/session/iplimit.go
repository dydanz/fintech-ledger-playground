package session

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/redis/go-redis/v9"
)

// IPLimitPrefix namespaces the per-address login failure counters:
// iam:login_ip:<IPKey>.
const IPLimitPrefix = "iam:login_ip:"

// IPLimit counts failed logins per client address (IAM phase H, Task H3),
// with the lockout's script: failures within window from the first one, and
// the failure that reaches the limit restarts the window, so the address is
// refused for a full window from then.
type IPLimit struct {
	rdb      redis.UniversalClient
	failures int
	window   time.Duration
}

// NewIPLimit counts up to failures failed logins per address in window.
func NewIPLimit(rdb redis.UniversalClient, failures int, window time.Duration) *IPLimit {
	return &IPLimit{rdb: rdb, failures: failures, window: window}
}

// IPKey is the counter's key part for addr: an IPv4 address as is, an IPv6
// address by its /64 (one host usually holds a whole /64), an IPv4-mapped
// IPv6 address as its IPv4 form. ok is false when addr isn't an address.
func IPKey(addr string) (key string, ok bool) {
	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return "", false
	}
	ip = ip.Unmap().WithZone("")
	if ip.Is4() {
		return ip.String(), true
	}
	p, err := ip.Prefix(64)
	if err != nil {
		return "", false
	}
	return p.String(), true
}

// Limited reports whether addr has reached the limit, the failures counted,
// and how long until the window ends. An addr that isn't an address is
// never limited (it isn't counted either).
func (l *IPLimit) Limited(ctx context.Context, addr string) (limited bool, failures int, retryAfter time.Duration, err error) {
	key, ok := IPKey(addr)
	if !ok {
		return false, 0, 0, nil
	}
	pipe := l.rdb.Pipeline()
	get := pipe.Get(ctx, IPLimitPrefix+key)
	ttl := pipe.PTTL(ctx, IPLimitPrefix+key)
	if _, err := pipe.Exec(ctx); err != nil && !errors.Is(err, redis.Nil) {
		return false, 0, 0, fmt.Errorf("redis ip limit get: %w", err)
	}
	n, err := get.Int()
	if errors.Is(err, redis.Nil) {
		return false, 0, 0, nil
	}
	if err != nil {
		return false, 0, 0, fmt.Errorf("redis ip limit get: %w", err)
	}
	if n < l.failures {
		return false, n, 0, nil
	}
	left := ttl.Val()
	if left <= 0 { // no expiry (shouldn't happen) or just expired: a full window
		left = l.window
	}
	return true, n, left, nil
}

// Fail records a failed login from addr and returns the failures in the
// window (0 for an addr that isn't an address: not counted).
func (l *IPLimit) Fail(ctx context.Context, addr string) (int, error) {
	key, ok := IPKey(addr)
	if !ok {
		return 0, nil
	}
	n, err := failScript.Run(ctx, l.rdb, []string{IPLimitPrefix + key}, l.failures, l.window.Milliseconds()).Int()
	if err != nil {
		return 0, fmt.Errorf("redis ip limit fail: %w", err)
	}
	return n, nil
}
