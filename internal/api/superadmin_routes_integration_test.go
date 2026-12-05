//go:build integration

package api_test

import (
	"testing"

	"github.com/gin-gonic/gin"

	"fintech-ledger-playground/internal/iam/guard/guardtest"
)

// A super admin made by bootstrap-superadmin passes the guard on every API
// route of iam-api and ledger-api (plan M2.4): their effective access, read
// from Postgres, holds every route's code.
func TestSuperAdminPassesEveryRoute(t *testing.T) {
	id, codes := guardtest.SuperAdmin(t)
	t.Run("iam-api", func(t *testing.T) {
		h := newHarness(t)
		guardtest.PassesEveryRoute(t, h.srv.(*gin.Engine), "iam-api", "/api/v1", h.rdb, id, codes)
	})
	t.Run("ledger-api", func(t *testing.T) {
		r, _, rdb := newLedgerRouter(t, emptyStore{})
		guardtest.PassesEveryRoute(t, r, "ledger-api", "/api/v1/ledger", rdb, id, codes)
	})
}
