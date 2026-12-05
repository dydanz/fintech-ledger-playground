package console_test

import (
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"fintech-ledger-playground/internal/iam/guard"
	"fintech-ledger-playground/internal/iam/guard/guardtest"
)

// opsUser is the ops user logged in with opsTok.
const opsUser = "01a1c4f9-0000-7000-8000-0000000000bb"

// testGuard returns a guard on a fresh Redis where userTok is userA's
// session with a customer's access and opsTok is opsUser's, with a
// customer's and an ops viewer's, as iam-api's login would leave them.
func testGuard(t *testing.T) (*guard.Guard, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1})
	t.Cleanup(func() { rdb.Close() })
	guardtest.Login(t, rdb, userTok, userA, guardtest.Codes("customer")...)
	guardtest.Login(t, rdb, opsTok, opsUser, append(guardtest.Codes("customer"), guardtest.Codes("ops-viewer")...)...)
	return guard.New(rdb), mr
}
