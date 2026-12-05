//go:build integration

package guard_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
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

// The script against a real Redis: miniredis runs Lua in gopher-lua, so
// this checks the reply types, PTTL and the refresh on the server the
// services use.
func TestGuardAgainstRedis(t *testing.T) {
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("TEST_REDIS_ADDR not set")
	}
	rdb := redis.NewClient(&redis.Options{Addr: addr, Username: os.Getenv("TEST_REDIS_USERNAME"), Password: os.Getenv("TEST_REDIS_PASSWORD")})
	t.Cleanup(func() { rdb.Close() })
	ctx := context.Background()
	// An empty script cache: the first EVALSHA gets NOSCRIPT and falls back to
	// EVAL, as after a Redis restart.
	_ = rdb.ScriptFlush(ctx).Err()

	gin.SetMode(gin.TestMode)
	r, err := api.NewBaseEngine(logger.New(io.Discard, slog.LevelInfo, "test"), nil, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	r.GET(path, guard.New(rdb).Require(code), func(c *gin.Context) { c.Status(http.StatusOK) })
	get := func(tok string) int {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code
	}
	login := func(user string, codes ...string) (string, string) {
		tok, _ := token.Generate()
		h := token.Hash(tok)
		t.Cleanup(func() {
			rdb.Del(ctx, session.KeyPrefix+h, session.IdlePrefix+h, session.UserIndexPrefix+user, access.KeyPrefix+user)
		})
		if err := session.NewRedisStore(rdb).Create(ctx, h, user, time.Hour); err != nil {
			t.Fatal(err)
		}
		if err := access.New(rdb).Replace(ctx, user, codes, 0); err != nil {
			t.Fatal(err)
		}
		return tok, h
	}
	user := func(n string) string { return "itest-guard-" + n + "-" + time.Now().Format("150405.000000000") }

	tok, h := login(user("ok"), code)
	// 28 min left on the idle key: the request pushes it back to 30 min.
	rdb.PExpire(ctx, session.IdlePrefix+h, 28*time.Minute)
	if got := get(tok); got != http.StatusOK {
		t.Fatalf("allowed: status %d", got)
	}
	if ttl := rdb.PTTL(ctx, session.IdlePrefix+h).Val(); ttl < 29*time.Minute+50*time.Second || ttl > session.IdleTimeout {
		t.Fatalf("idle TTL after a request = %v, want ~30m", ttl)
	}
	// 29 min 30 s left: no write.
	rdb.PExpire(ctx, session.IdlePrefix+h, 29*time.Minute+30*time.Second)
	_ = get(tok)
	if ttl := rdb.PTTL(ctx, session.IdlePrefix+h).Val(); ttl > 29*time.Minute+30*time.Second {
		t.Fatalf("idle TTL = %v, want it not rewritten", ttl)
	}

	tok, _ = login(user("forbidden"), "iam.profile.update")
	if got := get(tok); got != http.StatusForbidden {
		t.Fatalf("not granted: status %d, want 403", got)
	}

	tok, h = login(user("idle"), code)
	rdb.Del(ctx, session.IdlePrefix+h)
	if got := get(tok); got != http.StatusUnauthorized {
		t.Fatalf("idle expired: status %d, want 401", got)
	}

	u := user("noset")
	tok, _ = login(u, code)
	rdb.Del(ctx, access.KeyPrefix+u)
	if got := get(tok); got != http.StatusUnauthorized {
		t.Fatalf("no access set: status %d, want 401", got)
	}

	tok, _ = token.Generate()
	if got := get(tok); got != http.StatusUnauthorized {
		t.Fatalf("no session: status %d, want 401", got)
	}
}
