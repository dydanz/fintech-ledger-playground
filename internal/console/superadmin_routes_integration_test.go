//go:build integration

package console_test

import (
	"testing"

	"fintech-ledger-playground/internal/console"
	"fintech-ledger-playground/internal/iam/guard/guardtest"
)

// A super admin passes the guard on every console API route (plan M2.4).
func TestSuperAdminPassesEveryRoute(t *testing.T) {
	id, codes := guardtest.SuperAdmin(t)
	r, rdb := walkRouter(t)
	guardtest.PassesEveryRoute(t, r, "console", console.APIPrefix, rdb, id, codes)
}
