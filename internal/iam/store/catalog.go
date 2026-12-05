// Package store is IAM's PostgreSQL layer (schema iam). It doesn't log;
// callers log their own events.
package store

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"fintech-ledger-playground/internal/iam/audit"
	"fintech-ledger-playground/internal/iam/catalog"
)

// syncLockKey serialises catalog syncs, so two replicas starting at once
// don't race (pg_advisory_xact_lock).
const syncLockKey = 0x1A4D0001

// grantedByCatalog is role_access.granted_by for the sync's own grants.
const grantedByCatalog = "catalog"

type Store struct {
	db      *pgxpool.Pool
	audit   *audit.Writer
	refresh Refresher
}

func New(db *pgxpool.Pool, aw *audit.Writer) *Store { return &Store{db: db, audit: aw} }

// Refresher rebuilds the Redis access sets of the users with sessions
// (access.Cache), reading through tx.
type Refresher interface {
	Refresh(ctx context.Context, tx pgx.Tx, userIDs []string) error
}

// WithRefresher returns a copy of s whose writes keep the access sets in
// step (TRD §6.4). Without one, nothing is refreshed.
func (s *Store) WithRefresher(r Refresher) *Store {
	c := *s
	c.refresh = r
	return &c
}

// ErrCacheStale: the change committed, but the access sets of some logged-in
// users couldn't be refreshed. It only adds access (removals refresh inside
// the transaction), so those users get it at their next login.
var ErrCacheStale = errors.New("access cache not refreshed")

// SyncResult lists the codes a sync changed.
type SyncResult struct {
	Added     []string `json:"added,omitempty"`     // new entries; their Roles and super-admin granted
	Retired   []string `json:"retired,omitempty"`   // no longer in the code: out of everyone's access
	Revived   []string `json:"revived,omitempty"`   // back in the code: retired_at cleared, Roles not granted again
	Updated   []string `json:"updated,omitempty"`   // kind, service, method, path or description changed
	Regranted []string `json:"regranted,omitempty"` // super-admin grants restored
}

func (r SyncResult) Empty() bool {
	return len(r.Added)+len(r.Retired)+len(r.Revived)+len(r.Updated)+len(r.Regranted) == 0
}

var errDiffOnly = errors.New("catalog diff: rolled back")

// SyncCatalog makes iam.access match entries (their stored kinds), in one
// transaction, and records any change as one catalog.synced audit row.
//
// With a Refresher, the logged-in holders of retired entries lose them
// inside the transaction (if Redis fails, nothing is synced), and the
// holders of added, revived and re-granted entries get them once it commits
// (if Redis fails then, the sync stands and the error wraps ErrCacheStale).
func (s *Store) SyncCatalog(ctx context.Context, entries []catalog.Entry) (SyncResult, error) {
	var r SyncResult
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var err error
		if r, err = s.sync(ctx, tx, entries); err != nil {
			return err
		}
		return s.refreshHolders(ctx, tx, r.Retired)
	})
	if err != nil {
		return r, err
	}
	gained := slices.Concat(r.Added, r.Revived, r.Regranted)
	if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error { return s.refreshHolders(ctx, tx, gained) }); err != nil {
		return r, fmt.Errorf("%w: %v", ErrCacheStale, err)
	}
	return r, nil
}

// refreshHolders refreshes the access sets of everyone granted any of codes.
func (s *Store) refreshHolders(ctx context.Context, tx pgx.Tx, codes []string) error {
	if s.refresh == nil || len(codes) == 0 {
		return nil
	}
	users, err := strings(ctx, tx, "holders of codes", `SELECT DISTINCT ug.user_id::text
		FROM iam.access a
		JOIN iam.role_access ra ON ra.access_id = a.id
		JOIN iam.group_roles gr ON gr.role_id = ra.role_id
		JOIN iam.user_groups ug ON ug.group_id = gr.group_id
		WHERE a.code = ANY($1) ORDER BY 1`, codes)
	if err != nil {
		return err
	}
	if err := s.refresh.Refresh(ctx, tx, users); err != nil {
		return fmt.Errorf("catalog: refresh access: %w", err)
	}
	return nil
}

// CatalogDiff reports what SyncCatalog would change, without changing it:
// the same sync, rolled back.
func (s *Store) CatalogDiff(ctx context.Context, entries []catalog.Entry) (SyncResult, error) {
	var r SyncResult
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var err error
		if r, err = s.sync(ctx, tx, entries); err != nil {
			return err
		}
		return errDiffOnly
	})
	if errors.Is(err, errDiffOnly) {
		err = nil
	}
	return r, err
}

type accessRow struct {
	id, kind, service, method, path, description string
	retired                                      bool
}

func (s *Store) sync(ctx context.Context, tx pgx.Tx, entries []catalog.Entry) (SyncResult, error) {
	var r SyncResult
	if err := catalog.Validate(entries); err != nil {
		return r, fmt.Errorf("catalog: %w", err)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(syncLockKey)); err != nil {
		return r, fmt.Errorf("catalog: lock: %w", err)
	}

	existing := map[string]accessRow{}
	rows, err := tx.Query(ctx, `SELECT code, id, kind, service, coalesce(method, ''), path, description, retired_at IS NOT NULL FROM iam.access`)
	if err != nil {
		return r, fmt.Errorf("catalog: read: %w", err)
	}
	for rows.Next() {
		var code string
		var a accessRow
		if err := rows.Scan(&code, &a.id, &a.kind, &a.service, &a.method, &a.path, &a.description, &a.retired); err != nil {
			rows.Close()
			return r, fmt.Errorf("catalog: scan: %w", err)
		}
		existing[code] = a
	}
	if err := rows.Err(); err != nil {
		return r, fmt.Errorf("catalog: read: %w", err)
	}

	inCode := map[string]bool{}
	for _, e := range entries {
		if !e.Stored() {
			continue
		}
		inCode[e.Code] = true
		a, ok := existing[e.Code]
		switch {
		case !ok:
			var id string
			if err := tx.QueryRow(ctx, `INSERT INTO iam.access (code, kind, service, method, path, description)
				VALUES ($1, $2, $3, nullif($4, ''), $5, $6) RETURNING id`,
				e.Code, string(e.Kind), e.Service, e.Method, e.Path, e.Description).Scan(&id); err != nil {
				return r, fmt.Errorf("catalog: insert %s: %w", e.Code, err)
			}
			for _, role := range e.Roles {
				if err := grant(ctx, tx, role, id); err != nil {
					return r, fmt.Errorf("catalog: grant %s to %s: %w", e.Code, role, err)
				}
			}
			r.Added = append(r.Added, e.Code)
			continue
		case a.retired:
			if _, err := tx.Exec(ctx, `UPDATE iam.access SET retired_at = NULL, updated_at = now() WHERE id = $1`, a.id); err != nil {
				return r, fmt.Errorf("catalog: revive %s: %w", e.Code, err)
			}
			r.Revived = append(r.Revived, e.Code)
		}
		if a.kind != string(e.Kind) || a.service != e.Service || a.method != e.Method || a.path != e.Path || a.description != e.Description {
			if _, err := tx.Exec(ctx, `UPDATE iam.access SET kind = $2, service = $3, method = nullif($4, ''), path = $5,
					description = $6, updated_at = now() WHERE id = $1`,
				a.id, string(e.Kind), e.Service, e.Method, e.Path, e.Description); err != nil {
				return r, fmt.Errorf("catalog: update %s: %w", e.Code, err)
			}
			r.Updated = append(r.Updated, e.Code)
		}
	}
	for code, a := range existing {
		if !inCode[code] && !a.retired {
			if _, err := tx.Exec(ctx, `UPDATE iam.access SET retired_at = now(), updated_at = now() WHERE id = $1`, a.id); err != nil {
				return r, fmt.Errorf("catalog: retire %s: %w", code, err)
			}
			r.Retired = append(r.Retired, code)
		}
	}

	// super-admin holds every live entry, whatever happened to its grants.
	regranted, err := tx.Query(ctx, `WITH ins AS (
			INSERT INTO iam.role_access (role_id, access_id, granted_by)
			SELECT r.id, a.id, $1 FROM iam.access a CROSS JOIN iam.roles r
			WHERE r.code = 'super-admin' AND a.retired_at IS NULL
			ON CONFLICT DO NOTHING
			RETURNING access_id)
		SELECT a.code FROM ins JOIN iam.access a ON a.id = ins.access_id`, grantedByCatalog)
	if err != nil {
		return r, fmt.Errorf("catalog: super-admin grants: %w", err)
	}
	for regranted.Next() {
		var code string
		if err := regranted.Scan(&code); err != nil {
			regranted.Close()
			return r, err
		}
		if !slices.Contains(r.Added, code) {
			r.Regranted = append(r.Regranted, code)
		}
	}
	if err := regranted.Err(); err != nil {
		return r, fmt.Errorf("catalog: super-admin grants: %w", err)
	}

	for _, l := range [][]string{r.Added, r.Retired, r.Revived, r.Updated, r.Regranted} {
		slices.Sort(l)
	}
	if r.Empty() {
		return r, nil
	}
	after := map[string]any{}
	for k, v := range map[string][]string{"added": r.Added, "retired": r.Retired, "revived": r.Revived, "updated": r.Updated, "regranted": r.Regranted} {
		if len(v) > 0 {
			after[k] = v
		}
	}
	if _, err := s.audit.Append(ctx, tx, audit.Event{ActorKind: audit.ActorSystem, Action: "catalog.synced",
		TargetType: "catalog", TargetID: "iam.access", After: after}); err != nil {
		return r, fmt.Errorf("catalog: audit: %w", err)
	}
	return r, nil
}

func grant(ctx context.Context, tx pgx.Tx, roleCode, accessID string) error {
	tag, err := tx.Exec(ctx, `INSERT INTO iam.role_access (role_id, access_id, granted_by)
		SELECT id, $2, $3 FROM iam.roles WHERE code = $1 ON CONFLICT DO NOTHING`, roleCode, accessID, grantedByCatalog)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM iam.roles WHERE code = $1)`, roleCode).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("no role %q", roleCode)
		}
	}
	return nil
}
