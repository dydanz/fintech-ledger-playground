package api_test

import (
	"testing"

	"github.com/gin-gonic/gin"

	"fintech-ledger-playground/internal/iam/guard/guardtest"
)

// Every iam-api route under /api/v1 is in the catalog, and each API route
// is behind the guard with its own code (TRD §6.3).
func TestIAMRoutesBehindTheGuard(t *testing.T) {
	h := newHarness(t)
	guardtest.WalkRoutes(t, h.srv.(*gin.Engine), "iam-api", "/api/v1", h.rdb)
}
