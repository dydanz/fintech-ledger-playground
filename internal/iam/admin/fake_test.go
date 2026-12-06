package admin_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"fintech-ledger-playground/internal/iam/admin"
	"fintech-ledger-playground/internal/iam/audit"
	"fintech-ledger-playground/internal/iam/store"
)

// fakeState is the IAM tables in memory.
type fakeState struct {
	groups     map[string]store.Group
	roles      map[string]store.Role
	access     map[string]store.Access
	users      map[string]string        // id -> status
	members    map[[2]string]*time.Time // {group, user} -> expires_at
	groupRoles map[[2]string]bool       // {group, role}
	roleAccess map[[2]string]bool       // {role, access}
	audit      []audit.Event
	history    map[string]int // user -> open token history rows
}

func (s *fakeState) clone() *fakeState {
	c := *s
	c.groups, c.roles, c.access, c.users = maps.Clone(s.groups), maps.Clone(s.roles), maps.Clone(s.access), maps.Clone(s.users)
	c.members, c.groupRoles, c.roleAccess = maps.Clone(s.members), maps.Clone(s.groupRoles), maps.Clone(s.roleAccess)
	c.audit, c.history = slices.Clone(s.audit), maps.Clone(s.history)
	return &c
}

// fakeStore commits a transaction's copy of the state, or drops it.
type fakeStore struct {
	mu      sync.Mutex
	state   *fakeState
	failOn  string // a Tx method that returns errPG
	commits int
}

var errPG = errors.New("pg down")

func newFakeStore() *fakeStore {
	return &fakeStore{state: &fakeState{
		groups: map[string]store.Group{}, roles: map[string]store.Role{}, access: map[string]store.Access{},
		users: map[string]string{}, members: map[[2]string]*time.Time{}, groupRoles: map[[2]string]bool{},
		roleAccess: map[[2]string]bool{}, history: map[string]int{},
	}}
}

func (f *fakeStore) Begin(context.Context) (admin.Tx, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return &fakeTx{f: f, s: f.state.clone()}, nil
}

// snapshot is the committed state.
func (f *fakeStore) snapshot() *fakeState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state.clone()
}

type fakeTx struct {
	f    *fakeStore
	s    *fakeState
	done bool
}

func (t *fakeTx) fail(m string) error {
	if t.f.failOn == m {
		return errPG
	}
	return nil
}

func (t *fakeTx) Raw() pgx.Tx { return nil }
func (t *fakeTx) Commit(context.Context) error {
	if err := t.fail("Commit"); err != nil {
		return err
	}
	t.f.mu.Lock()
	defer t.f.mu.Unlock()
	t.f.state, t.done = t.s, true
	t.f.commits++
	return nil
}
func (t *fakeTx) Rollback(context.Context) error            { t.done = true; return nil }
func (t *fakeTx) LockAdmins(context.Context) error          { return t.fail("LockAdmins") }
func (t *fakeTx) LockStructure(context.Context, bool) error { return t.fail("LockStructure") }
func (t *fakeTx) GroupPrivileged(_ context.Context, g string) (bool, error) {
	for k := range t.s.groupRoles {
		if k[0] == g && t.s.roles[k[1]].Privileged {
			return true, nil
		}
	}
	return false, nil
}

func (t *fakeTx) Group(_ context.Context, id string) (store.Group, error) {
	if g, ok := t.s.groups[id]; ok {
		return g, t.fail("Group")
	}
	return store.Group{}, store.ErrNotFound
}
func (t *fakeTx) GroupByCode(_ context.Context, code string) (store.Group, error) {
	for _, g := range t.s.groups {
		if g.Code == code {
			return g, nil
		}
	}
	return store.Group{}, store.ErrNotFound
}
func (t *fakeTx) Role(_ context.Context, id string) (store.Role, error) {
	if r, ok := t.s.roles[id]; ok {
		return r, nil
	}
	return store.Role{}, store.ErrNotFound
}
func (t *fakeTx) Access(_ context.Context, id string) (store.Access, error) {
	if a, ok := t.s.access[id]; ok {
		return a, nil
	}
	return store.Access{}, store.ErrNotFound
}
func (t *fakeTx) User(_ context.Context, id string) (store.UserState, error) {
	if st, ok := t.s.users[id]; ok {
		return store.UserState{ID: id, Status: st}, nil
	}
	return store.UserState{}, store.ErrNotFound
}
func (t *fakeTx) Membership(_ context.Context, groupID, userID string) (*store.Membership, error) {
	exp, ok := t.s.members[[2]string{groupID, userID}]
	if !ok {
		return nil, t.fail("Membership")
	}
	return &store.Membership{ExpiresAt: exp}, t.fail("Membership")
}
func active(exp *time.Time) bool { return exp == nil || exp.After(time.Now()) }
func (t *fakeTx) ActiveMembers(_ context.Context, groupID string) ([]string, error) {
	var out []string
	for k, exp := range t.s.members {
		if k[0] == groupID && active(exp) && t.s.users[k[1]] == "active" {
			out = append(out, k[1])
		}
	}
	slices.Sort(out)
	return out, nil
}
func (t *fakeTx) MembersOf(_ context.Context, groupIDs []string) ([]string, error) {
	var out []string
	for k := range t.s.members {
		if slices.Contains(groupIDs, k[0]) {
			out = append(out, k[1])
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}
func (t *fakeTx) GroupsWithRole(_ context.Context, roleID string) ([]string, error) {
	var out []string
	for k := range t.s.groupRoles {
		if k[1] == roleID {
			out = append(out, k[0])
		}
	}
	slices.Sort(out)
	return out, nil
}
func (t *fakeTx) HoldsRole(_ context.Context, userID, roleID string) (bool, error) {
	for k, exp := range t.s.members {
		if k[1] == userID && active(exp) && t.s.groupRoles[[2]string{k[0], roleID}] {
			return true, nil
		}
	}
	return false, nil
}
func (t *fakeTx) HasGroupRole(_ context.Context, g, r string) (bool, error) {
	return t.s.groupRoles[[2]string{g, r}], nil
}
func (t *fakeTx) HasRoleAccess(_ context.Context, r, a string) (bool, error) {
	return t.s.roleAccess[[2]string{r, a}], nil
}
func (t *fakeTx) CreateGroup(_ context.Context, g store.Group, _ string) (store.Group, error) {
	for _, o := range t.s.groups {
		if o.Code == g.Code {
			return store.Group{}, store.ErrConflict
		}
	}
	g.ID = "g-" + g.Code
	t.s.groups[g.ID] = g
	return g, t.fail("CreateGroup")
}
func (t *fakeTx) UpdateGroup(_ context.Context, g store.Group) error {
	t.s.groups[g.ID] = g
	return t.fail("UpdateGroup")
}
func (t *fakeTx) CreateRole(_ context.Context, r store.Role, _ string) (store.Role, error) {
	for _, o := range t.s.roles {
		if o.Code == r.Code {
			return store.Role{}, store.ErrConflict
		}
	}
	r.ID = "r-" + r.Code
	t.s.roles[r.ID] = r
	return r, t.fail("CreateRole")
}
func (t *fakeTx) UpdateRole(_ context.Context, r store.Role) error {
	t.s.roles[r.ID] = r
	return t.fail("UpdateRole")
}
func (t *fakeTx) PutMember(_ context.Context, g, u, _, _ string, exp *time.Time) error {
	t.s.members[[2]string{g, u}] = exp
	return t.fail("PutMember")
}
func (t *fakeTx) DeleteMember(_ context.Context, g, u string) error {
	delete(t.s.members, [2]string{g, u})
	return t.fail("DeleteMember")
}
func (t *fakeTx) AddGroupRole(_ context.Context, g, r, _ string) error {
	t.s.groupRoles[[2]string{g, r}] = true
	return t.fail("AddGroupRole")
}
func (t *fakeTx) DeleteGroupRole(_ context.Context, g, r string) error {
	delete(t.s.groupRoles, [2]string{g, r})
	return t.fail("DeleteGroupRole")
}
func (t *fakeTx) AddRoleAccess(_ context.Context, r, a, _ string) error {
	t.s.roleAccess[[2]string{r, a}] = true
	return t.fail("AddRoleAccess")
}
func (t *fakeTx) DeleteRoleAccess(_ context.Context, r, a string) error {
	delete(t.s.roleAccess, [2]string{r, a})
	return t.fail("DeleteRoleAccess")
}
func (t *fakeTx) SetUserStatus(_ context.Context, u, status string) error {
	t.s.users[u] = status
	return t.fail("SetUserStatus")
}
func (t *fakeTx) RevokeTokenHistory(_ context.Context, u string) (int64, error) {
	n := t.s.history[u]
	t.s.history[u] = 0
	return int64(n), t.fail("RevokeTokenHistory")
}
func (t *fakeTx) Append(_ context.Context, e audit.Event) error {
	if err := e.Validate(); err != nil {
		return err
	}
	t.s.audit = append(t.s.audit, e)
	return t.fail("Append")
}

// fakeCache records refreshes; err fails them.
type fakeCache struct {
	mu        sync.Mutex
	locked    [][]string
	refreshed [][]string
	dropped   [][]string
	err       error    // fails Refresh
	dropErr   error    // fails Drop
	order     []string // lock, revoke (fakeSessions), drop, in call order
}

func (c *fakeCache) Lock(_ context.Context, _ pgx.Tx, ids []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.locked = append(c.locked, slices.Clone(ids))
	c.order = append(c.order, "lock")
	return nil
}
func (c *fakeCache) Drop(_ context.Context, ids []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dropErr != nil {
		return c.dropErr
	}
	c.dropped = append(c.dropped, slices.Clone(ids))
	c.order = append(c.order, "drop")
	return nil
}
func (c *fakeCache) Refresh(_ context.Context, _ pgx.Tx, ids []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	c.refreshed = append(c.refreshed, slices.Clone(ids))
	return nil
}

// fakeSessions records RevokeAll calls.
type fakeSessions struct {
	revoked []string
	err     error
	cache   *fakeCache // shares its call order
}

func (s *fakeSessions) RevokeAll(_ context.Context, userID string) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	s.revoked = append(s.revoked, userID)
	s.cache.mu.Lock()
	s.cache.order = append(s.cache.order, "revoke")
	s.cache.mu.Unlock()
	return 2, nil
}

func (t *fakeTx) ExpiredMemberships(_ context.Context, limit int) ([]store.ExpiredMembership, error) {
	var out []store.ExpiredMembership
	for k, exp := range t.s.members {
		if exp != nil && !exp.After(time.Now()) {
			out = append(out, store.ExpiredMembership{GroupID: k[0], UserID: k[1], ExpiresAt: *exp})
		}
	}
	slices.SortFunc(out, func(a, b store.ExpiredMembership) int { return a.ExpiresAt.Compare(b.ExpiresAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, t.fail("ExpiredMemberships")
}
