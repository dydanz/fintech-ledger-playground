package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Querier is a pool or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// EffectiveAccess returns the codes userID holds, sorted (TRD §4.3): through
// every unexpired membership, while the user is active, live entries only.
// users is in public (TRD amendment), not iam.
func EffectiveAccess(ctx context.Context, q Querier, userID string) ([]string, error) {
	return strings(ctx, q, "effective access", `SELECT DISTINCT a.code
		FROM iam.user_groups ug
		JOIN users u            ON u.id = ug.user_id
		JOIN iam.group_roles gr ON gr.group_id = ug.group_id
		JOIN iam.role_access ra ON ra.role_id = gr.role_id
		JOIN iam.access a       ON a.id = ra.access_id
		WHERE ug.user_id = $1
		  AND u.status = 'active'
		  AND (ug.expires_at IS NULL OR ug.expires_at > now())
		  AND a.retired_at IS NULL
		ORDER BY a.code`, userID)
}

// The affected-user queries (TRD §6.4) return user ids, sorted, whatever
// the memberships' expiry: callers recompute each user's access anyway.

// MembersOfGroups returns the members of any of groupIDs.
func MembersOfGroups(ctx context.Context, q Querier, groupIDs []string) ([]string, error) {
	return strings(ctx, q, "members of groups", `SELECT DISTINCT user_id::text FROM iam.user_groups
		WHERE group_id = ANY($1::uuid[]) ORDER BY 1`, groupIDs)
}

// GroupsWithRole returns the groups that grant roleID.
func GroupsWithRole(ctx context.Context, q Querier, roleID string) ([]string, error) {
	return strings(ctx, q, "groups with role", `SELECT group_id::text FROM iam.group_roles
		WHERE role_id = $1 ORDER BY 1`, roleID)
}

// HoldersOfAccess returns the users granted accessID through any group and
// role.
func HoldersOfAccess(ctx context.Context, q Querier, accessID string) ([]string, error) {
	return strings(ctx, q, "holders of access", `SELECT DISTINCT ug.user_id::text
		FROM iam.role_access ra
		JOIN iam.group_roles gr ON gr.role_id = ra.role_id
		JOIN iam.user_groups ug ON ug.group_id = gr.group_id
		WHERE ra.access_id = $1 ORDER BY 1`, accessID)
}

func strings(ctx context.Context, q Querier, what, sql string, args ...any) ([]string, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}
