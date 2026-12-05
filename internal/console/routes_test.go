package console_test

import (
	"io"
	"log/slog"
	"net/http/httptest"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"fintech-ledger-playground/internal/console"
	"fintech-ledger-playground/internal/iam/guard"
	"fintech-ledger-playground/internal/iam/guard/guardtest"
	"fintech-ledger-playground/internal/logger"
)

// Every /console/api route is in the catalog. The console's own API routes
// are behind the guard with their own codes; the proxied ones are checked
// by the service they're relayed to (TRD §6.3).
func TestConsoleRoutesBehindTheGuard(t *testing.T) {
	r, rdb := walkRouter(t)
	guardtest.WalkRoutes(t, r, "console", console.APIPrefix, rdb)
}

// walkRouter is the console with every feature on, its guard reading the
// returned miniredis.
func walkRouter(t *testing.T) (*gin.Engine, *redis.Client) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rdb := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	t.Cleanup(func() { rdb.Close() })
	authSrv := httptest.NewServer(&fakeProfiles{})
	t.Cleanup(authSrv.Close)
	ledSrv := httptest.NewServer(&fakeLedger{hits: map[string]int{}, stats: statsBody})
	t.Cleanup(ledSrv.Close)
	r, err := console.NewRouter(console.Deps{Logger: logger.New(io.Discard, slog.LevelDebug, "ledger-console"), Web: builtApp(),
		Auth:   console.Upstream{Name: "iam-api", BaseURL: authSrv.URL},
		Ledger: console.Upstream{Name: "ledger-api", BaseURL: ledSrv.URL},
		Demo:   console.DemoConfig{Enabled: true, OnboardingToken: onboardingTok, PaymentsToken: paymentsTok},
		Ops:    console.OpsConfig{ReadToken: readTok},
		Guard:  guard.New(rdb)})
	if err != nil {
		t.Fatal(err)
	}
	return r, rdb
}
