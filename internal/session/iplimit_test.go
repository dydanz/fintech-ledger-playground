package session

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// Review Focus 5: IPv6 addresses share a counter per /64.
func TestLoginIPKeyPer64(t *testing.T) {
	cases := map[string]string{
		"198.51.100.9":         "198.51.100.9",
		"::ffff:198.51.100.9":  "198.51.100.9",
		"2001:db8:1:2:aaaa::1": "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff::9": "2001:db8:1:2::/64",
		"2001:db8:1:3::1":      "2001:db8:1:3::/64",
		"fe80::1%eth0":         "fe80::/64",
	}
	for in, want := range cases {
		got, ok := IPKey(in)
		if !ok || got != want {
			t.Errorf("IPKey(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "not-an-ip", "198.51.100.9:80"} {
		if _, ok := IPKey(bad); ok {
			t.Errorf("IPKey(%q) ok, want not an address", bad)
		}
	}
}

func TestIPLimitSharesA64(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { rdb.Close() })
	l := NewIPLimit(rdb, 2, 10*time.Minute)
	ctx := context.Background()
	if _, err := l.Fail(ctx, "2001:db8:1:2::1"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Fail(ctx, "2001:db8:1:2::2"); err != nil {
		t.Fatal(err)
	}
	limited, n, retry, err := l.Limited(ctx, "2001:db8:1:2:dead::beef")
	if err != nil || !limited || n != 2 || retry <= 9*time.Minute || retry > 10*time.Minute {
		t.Fatalf("same /64: limited %v, n %d, retry %v, err %v", limited, n, retry, err)
	}
	if limited, _, _, _ := l.Limited(ctx, "2001:db8:1:3::1"); limited {
		t.Fatal("another /64 is limited")
	}
	// An address that doesn't parse is neither counted nor limited.
	if n, err := l.Fail(ctx, "not-an-ip"); n != 0 || err != nil {
		t.Fatalf("Fail(not-an-ip) = %d, %v", n, err)
	}
	if limited, _, _, err := l.Limited(ctx, "not-an-ip"); limited || err != nil {
		t.Fatalf("Limited(not-an-ip) = %v, %v", limited, err)
	}
}
