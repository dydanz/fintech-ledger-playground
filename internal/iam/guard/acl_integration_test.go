//go:build integration

package guard_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"fintech-ledger-playground/internal/api"
	"fintech-ledger-playground/internal/iam/access"
	"fintech-ledger-playground/internal/iam/guard"
	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/session"
	"fintech-ledger-playground/internal/token"
)

// redisAs connects as one of the stack's Redis users (docker-compose.yml,
// TRD §6.4). The test is skipped unless TEST_REDIS_ADDR and that user's
// password are set: iam's is TEST_REDIS_PASSWORD (with TEST_REDIS_USERNAME),
// the others TEST_REDIS_<USER>_PASSWORD.
func redisAs(t *testing.T, user string) *redis.Client {
	t.Helper()
	addr := os.Getenv("TEST_REDIS_ADDR")
	pwVar := "TEST_REDIS_" + strings.ToUpper(user) + "_PASSWORD"
	if user == "iam" {
		pwVar = "TEST_REDIS_PASSWORD"
	}
	pw := os.Getenv(pwVar)
	if addr == "" || pw == "" || (user == "iam" && os.Getenv("TEST_REDIS_USERNAME") != "iam") {
		t.Skipf("TEST_REDIS_ADDR or %s's credentials not set", user)
	}
	rdb := redis.NewClient(&redis.Options{Addr: addr, Username: user, Password: pw, MaxRetries: -1})
	t.Cleanup(func() { rdb.Close() })
	if err := rdb.Ping(context.Background()).Err(); err != nil {
		t.Fatalf("%s can't connect: %v", user, err)
	}
	return rdb
}

func noperm(t *testing.T, what string, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "NOPERM") {
		t.Errorf("%s: err = %v, want NOPERM", what, err)
	}
}

// The guard user (ledger-console) can't mint, change or end sessions or
// grant access, yet the guard still works through it: reads, plus the idle
// refresh.
func TestGuardUserCannotWrite(t *testing.T) {
	iam, g := redisAs(t, "iam"), redisAs(t, "guard")
	ctx := context.Background()
	noperm(t, "SET session:auth:x", g.Set(ctx, "session:auth:x", "y", time.Minute).Err())
	noperm(t, "SADD iam:access:u", g.SAdd(ctx, "iam:access:u", "x").Err())
	noperm(t, "DEL session:auth:x", g.Del(ctx, "session:auth:x").Err())
	noperm(t, "PEXPIRE session:auth:x", g.PExpire(ctx, "session:auth:x", time.Hour).Err())
	noperm(t, "GET idem:ledger:x", g.Get(ctx, "idem:ledger:x").Err())

	// iam-api logs a user in; the guard, as the guard user, allows them.
	user := "itest-acl-" + time.Now().Format("150405.000000000")
	tok, _ := token.Generate()
	h := token.Hash(tok)
	t.Cleanup(func() {
		iam.Del(ctx, session.KeyPrefix+h, session.IdlePrefix+h, session.UserIndexPrefix+user, access.KeyPrefix+user)
	})
	if err := session.NewRedisStore(iam).Create(ctx, h, user, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := access.New(iam).Replace(ctx, user, []string{code}, 0); err != nil {
		t.Fatal(err)
	}
	iam.PExpire(ctx, session.IdlePrefix+h, 28*time.Minute) // so the request refreshes it

	gin.SetMode(gin.TestMode)
	r, err := api.NewBaseEngine(logger.New(io.Discard, slog.LevelInfo, "test"), nil, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	r.GET(path, guard.New(g).Require(code), func(c *gin.Context) { c.Status(http.StatusOK) })
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("granted request as the guard user: %d %s", w.Code, w.Body)
	}
	if ttl := iam.PTTL(ctx, session.IdlePrefix+h).Val(); ttl < 29*time.Minute+50*time.Second {
		t.Fatalf("idle TTL after the request = %v: the guard user couldn't refresh it", ttl)
	}
}

// ledger-api's user is the guard's plus its idempotency cache; fraud-engine's
// sees only fraud:*. Neither can write a session or an access set.
func TestServiceUsersStayInTheirKeys(t *testing.T) {
	ctx := context.Background()
	t.Run("ledger", func(t *testing.T) {
		l := redisAs(t, "ledger")
		k := "idem:ledger:itest:" + time.Now().Format("150405.000000000")
		if err := l.Set(ctx, k, "x", time.Minute).Err(); err != nil {
			t.Fatalf("SET %s: %v", k, err)
		}
		if err := l.Get(ctx, k).Err(); err != nil {
			t.Fatalf("GET %s: %v", k, err)
		}
		noperm(t, "SET session:auth:x", l.Set(ctx, "session:auth:x", "y", time.Minute).Err())
		noperm(t, "SADD iam:access:u", l.SAdd(ctx, "iam:access:u", "x").Err())
		noperm(t, "GET fraud:seen:x", l.Get(ctx, "fraud:seen:x").Err())
	})
	t.Run("fraud", func(t *testing.T) {
		f := redisAs(t, "fraud")
		k := "fraud:seen:itest-" + time.Now().Format("150405.000000000")
		if err := f.SetNX(ctx, k, 1, time.Minute).Err(); err != nil {
			t.Fatalf("SET NX %s: %v", k, err)
		}
		noperm(t, "GET session:auth:x", f.Get(ctx, "session:auth:x").Err())
		noperm(t, "SISMEMBER iam:access:u", f.SIsMember(ctx, "iam:access:u", "x").Err())
		noperm(t, "GET idem:ledger:x", f.Get(ctx, "idem:ledger:x").Err())
		noperm(t, "FLUSHALL", f.FlushAll(ctx).Err())
	})
	t.Run("iam", func(t *testing.T) {
		i := redisAs(t, "iam")
		noperm(t, "GET idem:ledger:x", i.Get(ctx, "idem:ledger:x").Err())
		noperm(t, "GET fraud:seen:x", i.Get(ctx, "fraud:seen:x").Err())
		noperm(t, "FLUSHALL", i.FlushAll(ctx).Err())
	})
}

// No anonymous access: the default user is off.
func TestDefaultUserIsOff(t *testing.T) {
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" || os.Getenv("TEST_REDIS_USERNAME") != "iam" {
		t.Skip("TEST_REDIS_ADDR or the ACL users not set")
	}
	rdb := redis.NewClient(&redis.Options{Addr: addr, MaxRetries: -1})
	t.Cleanup(func() { rdb.Close() })
	if err := rdb.Get(context.Background(), "session:auth:x").Err(); err == nil || !strings.Contains(err.Error(), "NOAUTH") {
		t.Fatalf("anonymous GET: err = %v, want NOAUTH", err)
	}
}
