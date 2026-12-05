package guardtest

import (
	"context"
	"testing"

	"fintech-ledger-playground/internal/iam/audit"
	"fintech-ledger-playground/internal/iam/catalog"
	"fintech-ledger-playground/internal/iam/store"
	"fintech-ledger-playground/internal/testutil/pgtest"
)

// SuperAdmin bootstraps a super admin in a fresh database, after the
// catalog sync iam-api runs at startup, and returns their id and effective
// access (TRD §4.4). Skipped without TEST_DATABASE_URL, like pgtest.
func SuperAdmin(t *testing.T) (userID string, codes []string) {
	t.Helper()
	ctx := context.Background()
	db := pgtest.New(t)
	st := store.New(db, audit.NewWriter())
	if _, err := st.SyncCatalog(ctx, catalog.All()); err != nil {
		t.Fatal(err)
	}
	res, err := st.BootstrapSuperAdmin(ctx, store.Bootstrap{Email: "root@example.com", PasswordHash: "x",
		By: "guardtest", Reason: "super admin for the route walk"})
	if err != nil {
		t.Fatal(err)
	}
	if codes, err = store.EffectiveAccess(ctx, db, res.UserID); err != nil {
		t.Fatal(err)
	}
	return res.UserID, codes
}
