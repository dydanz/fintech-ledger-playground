// Package admin changes who can do what: groups, roles, memberships, grants
// and users (spec/2026-12-05 TRD - IAM §7.2). It enforces the rules (a
// reason for every change, nobody changes their own access, the last admin
// stays) and keeps Redis in step with Postgres in the safe order (§6.4):
//
//   - a removal locks the affected users, changes the database, rebuilds
//     their access sets in Redis while the transaction is still open, then
//     writes the audit row and commits. If Redis fails, nothing is
//     committed (ErrUnavailable, 503): Redis never holds access the database
//     took away.
//   - an addition commits with its audit row, then rebuilds the sets. If
//     Redis fails, the change stands and Result.CacheStale says so: the
//     users get the access at their next login.
//   - disabling a user, or ending their sessions, ends the sessions in Redis
//     and drops the user's access set first, then writes the database.
//
// Only users with a session have a set to rebuild (access.Cache.Refresh).
// Every call logs one iam.change event.
package admin

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"fintech-ledger-playground/internal/iam/audit"
	"fintech-ledger-playground/internal/iam/store"
	"fintech-ledger-playground/internal/logger"
)

// Actor is the admin making the change, and their request.
type Actor struct {
	UserID, IP, UserAgent, RequestID string
	system                           bool // the expiry job: audited with actor_kind system
}

// name is the actor in iam.change events.
func (a Actor) name() string {
	if a.system {
		return "system"
	}
	return a.UserID
}

var (
	ErrReasonRequired = errors.New("reason must be 10-500 characters")
	ErrSelfChange     = errors.New("nobody changes their own access")
	ErrLastAdmin      = errors.New("iam-admins and super-admins must keep an active member")
	ErrNotFound       = store.ErrNotFound
	ErrConflict       = store.ErrConflict
	ErrInvalid        = errors.New("invalid request")
	// ErrUnavailable: Redis couldn't be updated before a removal or a
	// disable, so nothing was changed (503).
	ErrUnavailable = errors.New("the session store couldn't be updated")
)

// Result of an addition.
type Result struct {
	CacheStale bool // committed, but some logged-in users' sets weren't rebuilt
}

// Update holds the fields of a group or role to change; nil leaves one.
type Update struct{ Name, Description *string }

// MaxExpiry is how far ahead a membership may expire.
const MaxExpiry = 90 * 24 * time.Hour

// Groups whose last active member can't go (TRD §7.2), with the role that
// makes them what they are.
var protected = map[string]string{"iam-admins": "iam-admin", "super-admins": "super-admin"}

// superAdminRole holds every live entry: the catalog sync re-grants any
// removed one, so its grants aren't edited by hand.
const superAdminRole = "super-admin"

// Tx is one change's transaction (store.AdminTx).
type Tx interface {
	Raw() pgx.Tx
	Commit(ctx context.Context) error
	Rollback(ctx context.Context) error
	LockAdmins(ctx context.Context) error
	LockStructure(ctx context.Context, exclusive bool) error

	Group(ctx context.Context, id string) (store.Group, error)
	GroupByCode(ctx context.Context, code string) (store.Group, error)
	Role(ctx context.Context, id string) (store.Role, error)
	Access(ctx context.Context, id string) (store.Access, error)
	User(ctx context.Context, id string) (store.UserState, error)
	Membership(ctx context.Context, groupID, userID string) (*store.Membership, error)
	ActiveMembers(ctx context.Context, groupID string) ([]string, error)
	MembersOf(ctx context.Context, groupIDs []string) ([]string, error)
	GroupsWithRole(ctx context.Context, roleID string) ([]string, error)
	GroupPrivileged(ctx context.Context, groupID string) (bool, error)
	HoldsRole(ctx context.Context, userID, roleID string) (bool, error)
	HasGroupRole(ctx context.Context, groupID, roleID string) (bool, error)
	HasRoleAccess(ctx context.Context, roleID, accessID string) (bool, error)

	CreateGroup(ctx context.Context, g store.Group, by string) (store.Group, error)
	UpdateGroup(ctx context.Context, g store.Group) error
	CreateRole(ctx context.Context, r store.Role, by string) (store.Role, error)
	UpdateRole(ctx context.Context, r store.Role) error
	PutMember(ctx context.Context, groupID, userID, by, reason string, expiresAt *time.Time) error
	DeleteMember(ctx context.Context, groupID, userID string) error
	AddGroupRole(ctx context.Context, groupID, roleID, by string) error
	DeleteGroupRole(ctx context.Context, groupID, roleID string) error
	AddRoleAccess(ctx context.Context, roleID, accessID, by string) error
	DeleteRoleAccess(ctx context.Context, roleID, accessID string) error
	SetUserStatus(ctx context.Context, userID, status string) error
	ExpiredMemberships(ctx context.Context, limit int) ([]store.ExpiredMembership, error)
	RevokeTokenHistory(ctx context.Context, userID string) (int64, error)
	Append(ctx context.Context, e audit.Event) error
}

type Store interface {
	Begin(ctx context.Context) (Tx, error)
}

// Cache is access.Cache.
type Cache interface {
	Lock(ctx context.Context, tx pgx.Tx, userIDs []string) error
	Refresh(ctx context.Context, tx pgx.Tx, userIDs []string) error
	Drop(ctx context.Context, userIDs []string) error
}

// Sessions is session.RedisStore.
type Sessions interface {
	RevokeAll(ctx context.Context, userID string) (int, error)
}

// PG is the Postgres store.
func PG(s *store.Store) Store { return pgStore{s} }

type pgStore struct{ s *store.Store }

func (p pgStore) Begin(ctx context.Context) (Tx, error) { return p.s.BeginAdmin(ctx) }

type Service struct {
	store    Store
	cache    Cache
	sessions Sessions
	now      func() time.Time
}

func New(st Store, c Cache, ss Sessions) *Service {
	return &Service{store: st, cache: c, sessions: ss, now: time.Now}
}

// --- the shape every change follows ---

type kind int

const (
	plain       kind = iota // no access moves: create, update, enable
	adding                  // database, commit, then Redis
	removing                // lock, database, Redis, commit
	endSessions             // lock, Redis (end the sessions, drop the sets), then the database
)

// op is one call, described for its event.
type op struct {
	action, targetType, targetID string
	privileged                   bool
	ended                        int // sessions ended (endSessions)
}

// step is a change in two parts. prepare checks the rules and returns the
// users whose sets the change touches; apply makes the change and returns
// its audit row, or nil when there's nothing to change.
type step struct {
	kind    kind
	prepare func(ctx context.Context, tx Tx) ([]string, error)
	apply   func(ctx context.Context, tx Tx) (*audit.Event, error)
}

func (s *Service) do(ctx context.Context, a Actor, o *op, reason string, st step) (Result, error) {
	log := logger.FromContext(ctx)
	reason = strings.TrimSpace(reason)
	if n := utf8.RuneCountInString(reason); n < 10 || n > 500 {
		return Result{}, s.refused(ctx, a, o, ErrReasonRequired)
	}
	tx, err := s.store.Begin(ctx)
	if err != nil {
		return Result{}, s.refused(ctx, a, o, err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) // a no-op once committed

	users, err := st.prepare(ctx, tx)
	if err != nil {
		return Result{}, s.refused(ctx, a, o, err)
	}
	switch st.kind {
	case removing:
		if err := s.cache.Lock(ctx, tx.Raw(), users); err != nil {
			return Result{}, s.refused(ctx, a, o, err)
		}
	case endSessions:
		// Under the users' locks, so a login can't build a set between the
		// sessions ending and the drop.
		if err := s.cache.Lock(ctx, tx.Raw(), users); err != nil {
			return Result{}, s.refused(ctx, a, o, err)
		}
		for _, u := range users {
			n, err := s.sessions.RevokeAll(ctx, u)
			if err != nil {
				return Result{}, s.refused(ctx, a, o, fmt.Errorf("%w: %v", ErrUnavailable, err))
			}
			o.ended += n
		}
		if err := s.cache.Drop(ctx, users); err != nil {
			return Result{}, s.refused(ctx, a, o, fmt.Errorf("%w: %v", ErrUnavailable, err))
		}
	}
	e, err := st.apply(ctx, tx)
	if err != nil {
		return Result{}, s.refused(ctx, a, o, err)
	}
	if e == nil { // already so: nothing written
		log.InfoContext(ctx, "access change made no difference", "event", "iam.change", "outcome", "success",
			"action", o.action, "target_type", o.targetType, "target_id", o.targetID, "actor", a.name(), "changed", false)
		return Result{}, nil
	}
	if st.kind == removing {
		if err := s.cache.Refresh(ctx, tx.Raw(), users); err != nil {
			log.ErrorContext(ctx, "access cache not updated: removal refused", "event", "iam.cache", "outcome", "failure",
				"reason", "refresh_failed", "action", o.action, "users", len(users), "error", err)
			return Result{}, s.refused(ctx, a, o, fmt.Errorf("%w: %v", ErrUnavailable, err))
		}
	}
	if a.system {
		e.ActorKind = audit.ActorSystem
	} else {
		e.ActorKind, e.ActorUserID = audit.ActorUser, &a.UserID
	}
	e.ActorIP, e.UserAgent, e.RequestID, e.Reason = a.IP, a.UserAgent, a.RequestID, reason
	if err := tx.Append(ctx, *e); err != nil {
		return Result{}, s.refused(ctx, a, o, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Result{}, s.refused(ctx, a, o, fmt.Errorf("commit: %w", err))
	}

	var res Result
	if st.kind == adding && len(users) > 0 {
		if err := s.refresh(ctx, users); err != nil {
			res.CacheStale = true
			log.ErrorContext(ctx, "access granted, access cache not updated", "event", "iam.cache", "outcome", "failure",
				"reason", "stale_grant", "action", o.action, "users", len(users), "error", err)
		}
	}
	attrs := []any{"event", "iam.change", "outcome", "success", "action", o.action, "target_type", o.targetType,
		"target_id", o.targetID, "actor", a.name()}
	if o.privileged {
		attrs = append(attrs, "privileged", true)
	}
	log.InfoContext(ctx, "access changed", attrs...)
	return res, nil
}

// refresh rebuilds the sets of users in a transaction of its own, after an
// addition committed.
func (s *Service) refresh(ctx context.Context, users []string) error {
	tx, err := s.store.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := s.cache.Refresh(ctx, tx.Raw(), users); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// refused logs the iam.change event of a call that changed nothing and
// returns err.
func (s *Service) refused(ctx context.Context, a Actor, o *op, err error) error {
	log := logger.FromContext(ctx)
	attrs := []any{"event", "iam.change", "action", o.action, "target_type", o.targetType, "target_id", o.targetID, "actor", a.name()}
	denied := map[error]string{ErrReasonRequired: "reason_required", ErrInvalid: "invalid_input", ErrSelfChange: "self_change",
		ErrLastAdmin: "last_admin", ErrNotFound: "not_found", ErrConflict: "conflict"}
	for sentinel, why := range denied {
		if errors.Is(err, sentinel) {
			log.WarnContext(ctx, "access change refused", append(attrs, "outcome", "denied", "reason", why)...)
			return err
		}
	}
	why := "pg_error"
	if errors.Is(err, ErrUnavailable) {
		why = "session_store_error"
	}
	log.ErrorContext(ctx, "access change failed", append(attrs, "outcome", "failure", "reason", why, "error", err)...)
	return err
}

// --- the rules ---

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// activeMember: an unexpired membership.
func activeMember(ctx context.Context, tx Tx, groupID, userID string) (bool, error) {
	m, err := tx.Membership(ctx, groupID, userID)
	if err != nil || m == nil {
		return false, err
	}
	return m.ExpiresAt == nil || m.ExpiresAt.After(time.Now()), nil
}

// lastAdmin refuses a change that would leave the protected group g
// without an active member, userID being the one leaving.
func lastAdmin(ctx context.Context, tx Tx, g store.Group, userID string) error {
	if _, ok := protected[g.Code]; !ok {
		return nil
	}
	members, err := tx.ActiveMembers(ctx, g.ID)
	if err != nil {
		return err
	}
	if len(members) == 1 && members[0] == userID {
		return ErrLastAdmin
	}
	return nil
}

func self(a Actor, userID string) error {
	if a.UserID == userID {
		return ErrSelfChange
	}
	return nil
}

func expiry(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC().Format(time.RFC3339)
}

// --- memberships ---

// AddMember adds userID to the group, or changes the expiry of their
// membership (nil: permanent; else in the future, at most MaxExpiry ahead).
func (s *Service) AddMember(ctx context.Context, a Actor, groupID, userID string, expiresAt *time.Time, reason string) (Result, error) {
	o := &op{action: "group.member_added", targetType: "user", targetID: userID}
	var g store.Group
	var before *store.Membership
	return s.do(ctx, a, o, reason, step{kind: adding,
		prepare: func(ctx context.Context, tx Tx) ([]string, error) {
			if now := s.now(); expiresAt != nil && (!expiresAt.After(now) || expiresAt.After(now.Add(MaxExpiry))) {
				return nil, invalid("expires_at must be in the future and at most 90 days away")
			}
			if err := self(a, userID); err != nil {
				return nil, err
			}
			if err := tx.LockStructure(ctx, false); err != nil {
				return nil, err
			}
			var err error
			if g, err = tx.Group(ctx, groupID); err != nil {
				return nil, err
			}
			if _, err := tx.User(ctx, userID); err != nil {
				return nil, err
			}
			if _, ok := protected[g.Code]; ok {
				if err := tx.LockAdmins(ctx); err != nil {
					return nil, err
				}
				if expiresAt != nil {
					if err := lastAdmin(ctx, tx, g, userID); err != nil {
						return nil, err
					}
				}
			}
			if o.privileged, err = tx.GroupPrivileged(ctx, g.ID); err != nil {
				return nil, err
			}
			if before, err = tx.Membership(ctx, g.ID, userID); err != nil {
				return nil, err
			}
			return []string{userID}, nil
		},
		apply: func(ctx context.Context, tx Tx) (*audit.Event, error) {
			if before != nil && before.ExpiresAt == nil && expiresAt == nil {
				return nil, nil
			}
			if err := tx.PutMember(ctx, g.ID, userID, a.UserID, strings.TrimSpace(reason), expiresAt); err != nil {
				return nil, err
			}
			e := &audit.Event{Action: o.action, TargetType: "user", TargetID: userID,
				After: map[string]any{"group": g.Code, "expires_at": expiry(expiresAt)}}
			if before != nil {
				e.Before = map[string]any{"group": g.Code, "expires_at": expiry(before.ExpiresAt)}
			}
			return e, nil
		},
	})
}

// RemoveMember takes userID out of the group.
func (s *Service) RemoveMember(ctx context.Context, a Actor, groupID, userID, reason string) error {
	o := &op{action: "group.member_removed", targetType: "user", targetID: userID}
	var g store.Group
	_, err := s.do(ctx, a, o, reason, step{kind: removing,
		prepare: func(ctx context.Context, tx Tx) ([]string, error) {
			if err := self(a, userID); err != nil {
				return nil, err
			}
			if err := tx.LockStructure(ctx, false); err != nil {
				return nil, err
			}
			var err error
			if g, err = tx.Group(ctx, groupID); err != nil {
				return nil, err
			}
			if _, ok := protected[g.Code]; ok {
				if err := tx.LockAdmins(ctx); err != nil {
					return nil, err
				}
			}
			m, err := tx.Membership(ctx, g.ID, userID)
			if err != nil {
				return nil, err
			}
			if m == nil {
				return nil, ErrNotFound
			}
			if err := lastAdmin(ctx, tx, g, userID); err != nil {
				return nil, err
			}
			return []string{userID}, nil
		},
		apply: func(ctx context.Context, tx Tx) (*audit.Event, error) {
			if err := tx.DeleteMember(ctx, g.ID, userID); err != nil {
				return nil, err
			}
			return &audit.Event{Action: o.action, TargetType: "user", TargetID: userID, Before: map[string]any{"group": g.Code}}, nil
		},
	})
	return err
}

// --- expired memberships (the expiry job) ---

// ExpiryBatch is how many expired memberships one ExpireMemberships call
// removes at most; the job runs again a minute later for the rest.
const ExpiryBatch = 500

// ExpireMemberships removes memberships past their expiry, each in its own
// transaction with the removal order (TRD §6.4: Redis, under the user's
// lock, before the commit) and an audit row group.member_expired with
// actor system. The guard already refuses the access once the expiry passes
// in Postgres (every access query skips expired rows); this takes it out of
// the logged-in users' sets in Redis and tidies the table.
//
// The last-admin rule doesn't apply: the membership has already ended, and
// keeping the row wouldn't give its access back. removed counts the
// memberships taken out; failed those that weren't (each logged as an
// iam.change failure, and retried on the next run). err is set only when
// the list couldn't be read.
func (s *Service) ExpireMemberships(ctx context.Context) (removed, failed int, err error) {
	tx, err := s.store.Begin(ctx)
	if err != nil {
		return 0, 0, err
	}
	expired, err := tx.ExpiredMemberships(ctx, ExpiryBatch)
	tx.Rollback(context.WithoutCancel(ctx))
	if err != nil {
		return 0, 0, err
	}
	for _, m := range expired {
		if ctx.Err() != nil {
			return removed, failed, ctx.Err()
		}
		done, err := s.expireMember(ctx, m)
		switch {
		case err != nil:
			failed++
		case done:
			removed++
		}
	}
	return removed, failed, nil
}

// expireMember removes one expired membership, unless it was renewed or
// removed since it was listed (done false, nothing written).
func (s *Service) expireMember(ctx context.Context, m store.ExpiredMembership) (done bool, err error) {
	a := Actor{system: true}
	o := &op{action: "group.member_expired", targetType: "user", targetID: m.UserID}
	var g store.Group
	var cur *store.Membership
	reason := "membership expired at " + m.ExpiresAt.UTC().Format(time.RFC3339)
	_, err = s.do(ctx, a, o, reason, step{kind: removing,
		prepare: func(ctx context.Context, tx Tx) ([]string, error) {
			if err := tx.LockStructure(ctx, false); err != nil {
				return nil, err
			}
			var err error
			if g, err = tx.Group(ctx, m.GroupID); err != nil {
				return nil, err
			}
			if _, ok := protected[g.Code]; ok {
				if err := tx.LockAdmins(ctx); err != nil {
					return nil, err
				}
			}
			if cur, err = tx.Membership(ctx, g.ID, m.UserID); err != nil {
				return nil, err
			}
			return []string{m.UserID}, nil
		},
		apply: func(ctx context.Context, tx Tx) (*audit.Event, error) {
			// Renewed (a new expiry, or permanent) or already gone: nothing to do.
			if cur == nil || cur.ExpiresAt == nil || cur.ExpiresAt.After(s.now()) {
				return nil, nil
			}
			if err := tx.DeleteMember(ctx, g.ID, m.UserID); err != nil {
				return nil, err
			}
			done = true
			return &audit.Event{Action: o.action, TargetType: "user", TargetID: m.UserID,
				Before: map[string]any{"group": g.Code, "expires_at": expiry(cur.ExpiresAt)}}, nil
		},
	})
	return done && err == nil, err
}

// --- a group's roles ---

// groupAndRole loads both and refuses a change to a group the actor is in
// (Review Focus 3: giving your own group a role is changing your own
// access).
func groupAndRole(ctx context.Context, tx Tx, a Actor, groupID, roleID string) (store.Group, store.Role, error) {
	g, err := tx.Group(ctx, groupID)
	if err != nil {
		return g, store.Role{}, err
	}
	r, err := tx.Role(ctx, roleID)
	if err != nil {
		return g, r, err
	}
	in, err := activeMember(ctx, tx, g.ID, a.UserID)
	if err != nil {
		return g, r, err
	}
	if in {
		return g, r, ErrSelfChange
	}
	return g, r, nil
}

func (s *Service) AddGroupRole(ctx context.Context, a Actor, groupID, roleID, reason string) (Result, error) {
	o := &op{action: "group.role_added", targetType: "group", targetID: groupID}
	var g store.Group
	var r store.Role
	return s.do(ctx, a, o, reason, step{kind: adding,
		prepare: func(ctx context.Context, tx Tx) ([]string, error) {
			if err := tx.LockStructure(ctx, false); err != nil {
				return nil, err
			}
			var err error
			if g, r, err = groupAndRole(ctx, tx, a, groupID, roleID); err != nil {
				return nil, err
			}
			o.privileged = r.Privileged
			return tx.MembersOf(ctx, []string{g.ID})
		},
		apply: func(ctx context.Context, tx Tx) (*audit.Event, error) {
			if has, err := tx.HasGroupRole(ctx, g.ID, r.ID); err != nil || has {
				return nil, err
			}
			if err := tx.AddGroupRole(ctx, g.ID, r.ID, a.UserID); err != nil {
				return nil, err
			}
			return &audit.Event{Action: o.action, TargetType: "group", TargetID: g.ID, After: map[string]any{"role": r.Code}}, nil
		},
	})
}

func (s *Service) RemoveGroupRole(ctx context.Context, a Actor, groupID, roleID, reason string) error {
	o := &op{action: "group.role_removed", targetType: "group", targetID: groupID}
	var g store.Group
	var r store.Role
	_, err := s.do(ctx, a, o, reason, step{kind: removing,
		prepare: func(ctx context.Context, tx Tx) ([]string, error) {
			if err := tx.LockStructure(ctx, true); err != nil {
				return nil, err
			}
			var err error
			if g, r, err = groupAndRole(ctx, tx, a, groupID, roleID); err != nil {
				return nil, err
			}
			if protected[g.Code] == r.Code {
				return nil, ErrLastAdmin // iam-admins without iam-admin has no admin
			}
			if has, err := tx.HasGroupRole(ctx, g.ID, r.ID); err != nil {
				return nil, err
			} else if !has {
				return nil, ErrNotFound
			}
			return tx.MembersOf(ctx, []string{g.ID})
		},
		apply: func(ctx context.Context, tx Tx) (*audit.Event, error) {
			if err := tx.DeleteGroupRole(ctx, g.ID, r.ID); err != nil {
				return nil, err
			}
			return &audit.Event{Action: o.action, TargetType: "group", TargetID: g.ID, Before: map[string]any{"role": r.Code}}, nil
		},
	})
	return err
}

// --- a role's access ---

// roleAndAccess loads both and refuses super-admin (it holds everything)
// and a role the actor holds.
func roleAndAccess(ctx context.Context, tx Tx, a Actor, roleID, accessID string) (store.Role, store.Access, error) {
	r, err := tx.Role(ctx, roleID)
	if err != nil {
		return r, store.Access{}, err
	}
	if r.Code == superAdminRole {
		return r, store.Access{}, invalid("super-admin holds every entry; its grants aren't changed by hand")
	}
	acc, err := tx.Access(ctx, accessID)
	if err != nil {
		return r, acc, err
	}
	holds, err := tx.HoldsRole(ctx, a.UserID, r.ID)
	if err != nil {
		return r, acc, err
	}
	if holds {
		return r, acc, ErrSelfChange
	}
	return r, acc, nil
}

// usersWithRole: the members of every group with the role.
func usersWithRole(ctx context.Context, tx Tx, roleID string) ([]string, error) {
	groups, err := tx.GroupsWithRole(ctx, roleID)
	if err != nil || len(groups) == 0 {
		return nil, err
	}
	return tx.MembersOf(ctx, groups)
}

func (s *Service) AddRoleAccess(ctx context.Context, a Actor, roleID, accessID, reason string) (Result, error) {
	o := &op{action: "role.access_added", targetType: "role", targetID: roleID}
	var r store.Role
	var acc store.Access
	return s.do(ctx, a, o, reason, step{kind: adding,
		prepare: func(ctx context.Context, tx Tx) ([]string, error) {
			if err := tx.LockStructure(ctx, false); err != nil {
				return nil, err
			}
			var err error
			if r, acc, err = roleAndAccess(ctx, tx, a, roleID, accessID); err != nil {
				return nil, err
			}
			if acc.Retired {
				return nil, invalid("%s is retired", acc.Code)
			}
			o.privileged = r.Privileged
			return usersWithRole(ctx, tx, r.ID)
		},
		apply: func(ctx context.Context, tx Tx) (*audit.Event, error) {
			if has, err := tx.HasRoleAccess(ctx, r.ID, acc.ID); err != nil || has {
				return nil, err
			}
			if err := tx.AddRoleAccess(ctx, r.ID, acc.ID, a.UserID); err != nil {
				return nil, err
			}
			return &audit.Event{Action: o.action, TargetType: "role", TargetID: r.ID, After: map[string]any{"access": acc.Code}}, nil
		},
	})
}

func (s *Service) RemoveRoleAccess(ctx context.Context, a Actor, roleID, accessID, reason string) error {
	o := &op{action: "role.access_removed", targetType: "role", targetID: roleID}
	var r store.Role
	var acc store.Access
	_, err := s.do(ctx, a, o, reason, step{kind: removing,
		prepare: func(ctx context.Context, tx Tx) ([]string, error) {
			if err := tx.LockStructure(ctx, true); err != nil {
				return nil, err
			}
			var err error
			if r, acc, err = roleAndAccess(ctx, tx, a, roleID, accessID); err != nil {
				return nil, err
			}
			if has, err := tx.HasRoleAccess(ctx, r.ID, acc.ID); err != nil {
				return nil, err
			} else if !has {
				return nil, ErrNotFound
			}
			return usersWithRole(ctx, tx, r.ID)
		},
		apply: func(ctx context.Context, tx Tx) (*audit.Event, error) {
			if err := tx.DeleteRoleAccess(ctx, r.ID, acc.ID); err != nil {
				return nil, err
			}
			return &audit.Event{Action: o.action, TargetType: "role", TargetID: r.ID, Before: map[string]any{"access": acc.Code}}, nil
		},
	})
	return err
}

// --- groups and roles ---

var codeFormat = regexp.MustCompile(`^[a-z][a-z0-9-]{1,49}$`)

func validDetails(name, description string) error {
	if n := utf8.RuneCountInString(name); n < 1 || n > 100 {
		return invalid("name must be 1-100 characters")
	}
	if utf8.RuneCountInString(description) > 500 {
		return invalid("description must be at most 500 characters")
	}
	return nil
}

func validNew(code, name, description string) error {
	if !codeFormat.MatchString(code) {
		return invalid("code must be 2-50 lower-case letters, digits or dashes, starting with a letter")
	}
	return validDetails(name, description)
}

// applyUpdate returns the changed fields, before and after.
func applyUpdate(name, description *string, u Update) (before, after map[string]any) {
	before, after = map[string]any{}, map[string]any{}
	if u.Name != nil && strings.TrimSpace(*u.Name) != *name {
		before["name"], after["name"] = *name, strings.TrimSpace(*u.Name)
		*name = strings.TrimSpace(*u.Name)
	}
	if u.Description != nil && *u.Description != *description {
		before["description"], after["description"] = *description, *u.Description
		*description = *u.Description
	}
	return before, after
}

func (s *Service) CreateGroup(ctx context.Context, a Actor, g store.Group, reason string) (store.Group, error) {
	o := &op{action: "group.created", targetType: "group"}
	g.Name = strings.TrimSpace(g.Name)
	_, err := s.do(ctx, a, o, reason, step{kind: plain,
		prepare: func(context.Context, Tx) ([]string, error) { return nil, validNew(g.Code, g.Name, g.Description) },
		apply: func(ctx context.Context, tx Tx) (*audit.Event, error) {
			var err error
			if g, err = tx.CreateGroup(ctx, g, a.UserID); err != nil {
				return nil, err
			}
			o.targetID = g.ID
			return &audit.Event{Action: o.action, TargetType: "group", TargetID: g.ID,
				After: map[string]any{"code": g.Code, "name": g.Name, "description": g.Description}}, nil
		},
	})
	if err != nil {
		return store.Group{}, err
	}
	return g, nil
}

func (s *Service) UpdateGroup(ctx context.Context, a Actor, groupID string, u Update, reason string) (store.Group, error) {
	o := &op{action: "group.updated", targetType: "group", targetID: groupID}
	var g store.Group
	_, err := s.do(ctx, a, o, reason, step{kind: plain,
		prepare: func(ctx context.Context, tx Tx) ([]string, error) {
			var err error
			g, err = tx.Group(ctx, groupID)
			return nil, err
		},
		apply: func(ctx context.Context, tx Tx) (*audit.Event, error) {
			before, after := applyUpdate(&g.Name, &g.Description, u)
			if len(after) == 0 {
				return nil, nil
			}
			if err := validDetails(g.Name, g.Description); err != nil {
				return nil, err
			}
			if err := tx.UpdateGroup(ctx, g); err != nil {
				return nil, err
			}
			return &audit.Event{Action: o.action, TargetType: "group", TargetID: g.ID, Before: before, After: after}, nil
		},
	})
	if err != nil {
		return store.Group{}, err
	}
	return g, nil
}

func (s *Service) CreateRole(ctx context.Context, a Actor, r store.Role, reason string) (store.Role, error) {
	o := &op{action: "role.created", targetType: "role"}
	r.Name = strings.TrimSpace(r.Name)
	_, err := s.do(ctx, a, o, reason, step{kind: plain,
		prepare: func(context.Context, Tx) ([]string, error) { return nil, validNew(r.Code, r.Name, r.Description) },
		apply: func(ctx context.Context, tx Tx) (*audit.Event, error) {
			var err error
			if r, err = tx.CreateRole(ctx, r, a.UserID); err != nil {
				return nil, err
			}
			o.targetID = r.ID
			return &audit.Event{Action: o.action, TargetType: "role", TargetID: r.ID,
				After: map[string]any{"code": r.Code, "name": r.Name, "description": r.Description, "privileged": r.Privileged}}, nil
		},
	})
	if err != nil {
		return store.Role{}, err
	}
	return r, nil
}

// UpdateRole changes the name and description; privileged is fixed at
// creation, so the privileged-grant alert can't be switched off.
func (s *Service) UpdateRole(ctx context.Context, a Actor, roleID string, u Update, reason string) (store.Role, error) {
	o := &op{action: "role.updated", targetType: "role", targetID: roleID}
	var r store.Role
	_, err := s.do(ctx, a, o, reason, step{kind: plain,
		prepare: func(ctx context.Context, tx Tx) ([]string, error) {
			var err error
			r, err = tx.Role(ctx, roleID)
			return nil, err
		},
		apply: func(ctx context.Context, tx Tx) (*audit.Event, error) {
			before, after := applyUpdate(&r.Name, &r.Description, u)
			if len(after) == 0 {
				return nil, nil
			}
			if err := validDetails(r.Name, r.Description); err != nil {
				return nil, err
			}
			if err := tx.UpdateRole(ctx, r); err != nil {
				return nil, err
			}
			return &audit.Event{Action: o.action, TargetType: "role", TargetID: r.ID, Before: before, After: after}, nil
		},
	})
	if err != nil {
		return store.Role{}, err
	}
	return r, nil
}

// --- users ---

// DisableUser ends the user's sessions, then disables them and stamps their
// token history. The last active member of iam-admins or super-admins
// can't be disabled.
func (s *Service) DisableUser(ctx context.Context, a Actor, userID, reason string) error {
	o := &op{action: "user.disabled", targetType: "user", targetID: userID}
	var u store.UserState
	_, err := s.do(ctx, a, o, reason, step{kind: endSessions,
		prepare: func(ctx context.Context, tx Tx) ([]string, error) {
			if err := self(a, userID); err != nil {
				return nil, err
			}
			if err := tx.LockAdmins(ctx); err != nil {
				return nil, err
			}
			var err error
			if u, err = tx.User(ctx, userID); err != nil {
				return nil, err
			}
			if u.Status == "disabled" {
				return nil, nil
			}
			for _, code := range slices.Sorted(maps.Keys(protected)) {
				g, err := tx.GroupByCode(ctx, code)
				if err != nil {
					return nil, err
				}
				if err := lastAdmin(ctx, tx, g, userID); err != nil {
					return nil, err
				}
			}
			return []string{userID}, nil
		},
		apply: func(ctx context.Context, tx Tx) (*audit.Event, error) {
			if u.Status == "disabled" {
				return nil, nil
			}
			if err := tx.SetUserStatus(ctx, userID, "disabled"); err != nil {
				return nil, err
			}
			if _, err := tx.RevokeTokenHistory(ctx, userID); err != nil {
				return nil, err
			}
			return &audit.Event{Action: o.action, TargetType: "user", TargetID: userID,
				Before: map[string]any{"status": "active"}, After: map[string]any{"status": "disabled"}}, nil
		},
	})
	return err
}

func (s *Service) EnableUser(ctx context.Context, a Actor, userID, reason string) error {
	o := &op{action: "user.enabled", targetType: "user", targetID: userID}
	var u store.UserState
	_, err := s.do(ctx, a, o, reason, step{kind: plain,
		prepare: func(ctx context.Context, tx Tx) ([]string, error) {
			if err := self(a, userID); err != nil {
				return nil, err
			}
			var err error
			u, err = tx.User(ctx, userID)
			return nil, err
		},
		apply: func(ctx context.Context, tx Tx) (*audit.Event, error) {
			if u.Status == "active" {
				return nil, nil
			}
			if err := tx.SetUserStatus(ctx, userID, "active"); err != nil {
				return nil, err
			}
			return &audit.Event{Action: o.action, TargetType: "user", TargetID: userID,
				Before: map[string]any{"status": "disabled"}, After: map[string]any{"status": "active"}}, nil
		},
	})
	return err
}

// RevokeSessions ends every session of the user, then stamps their token
// history. Their own sessions end with logout or a password change.
func (s *Service) RevokeSessions(ctx context.Context, a Actor, userID, reason string) error {
	o := &op{action: "session.revoked", targetType: "user", targetID: userID}
	_, err := s.do(ctx, a, o, reason, step{kind: endSessions,
		prepare: func(ctx context.Context, tx Tx) ([]string, error) {
			if err := self(a, userID); err != nil {
				return nil, err
			}
			if _, err := tx.User(ctx, userID); err != nil {
				return nil, err
			}
			return []string{userID}, nil
		},
		apply: func(ctx context.Context, tx Tx) (*audit.Event, error) {
			n, err := tx.RevokeTokenHistory(ctx, userID)
			if err != nil {
				return nil, err
			}
			return &audit.Event{Action: o.action, TargetType: "user", TargetID: userID, After: map[string]any{"sessions_ended": o.ended, "history_revoked": n}}, nil
		},
	})
	return err
}
