package api_test

import (
	"testing"

	"fintech-ledger-playground/internal/iam/guard/guardtest"
)

// Every ledger-api user route is in the catalog and behind the guard with
// its own code. /internal/v1 uses service tokens and isn't in the catalog
// (TRD §2, Q7).
func TestLedgerUserRoutesBehindTheGuard(t *testing.T) {
	r, _, rdb := newLedgerRouter(t, emptyStore{})
	guardtest.WalkRoutes(t, r, "ledger-api", "/api/v1/ledger", rdb)
}
