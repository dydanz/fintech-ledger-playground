package store

import (
	"context"
	"encoding/json"
	"fmt"
	stdstrings "strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// The reads of the admin and self API (TRD §8). They return what the
// handlers answer with, so the types carry their JSON names. Lists are
// sorted and never nil.

// PageSize is how many rows a paged list returns at most.
const PageSize = 100

type UserSummary struct {
	ID         string     `json:"id"`
	Email      string     `json:"email"`
	FullName   string     `json:"full_name"`
	Status     string     `json:"status"`
	Groups     []string   `json:"groups"` // codes of unexpired memberships
	CreatedAt  time.Time  `json:"created_at"`
	DisabledAt *time.Time `json:"disabled_at"`
}

type UserFilter struct {
	Q      string // part of the email or name, any case
	Group  string // a group code: unexpired members only
	Status string // active or disabled
	After  string // the last id of the previous page
}

type UserPage struct {
	Users      []UserSummary `json:"users"`
	NextCursor string        `json:"next_cursor,omitempty"`
}

// likeEscape makes s a literal LIKE pattern.
func likeEscape(s string) string {
	return stdstrings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

const userGroups = `COALESCE((SELECT array_agg(g.code ORDER BY g.code) FROM iam.user_groups ug JOIN iam.groups g ON g.id = ug.group_id
	WHERE ug.user_id = u.id AND (ug.expires_at IS NULL OR ug.expires_at > now())), '{}')`

// ListUsers returns a page of users ordered by id.
func (s *Store) ListUsers(ctx context.Context, f UserFilter) (UserPage, error) {
	q := `SELECT u.id::text, u.email, u.full_name, u.status, ` + userGroups + `, u.created_at, u.disabled_at
		FROM users u
		WHERE ($1 = '' OR u.email ILIKE '%' || $1 || '%' OR u.full_name ILIKE '%' || $1 || '%')
		  AND ($2 = '' OR EXISTS (SELECT 1 FROM iam.user_groups ug JOIN iam.groups g ON g.id = ug.group_id
		         WHERE ug.user_id = u.id AND g.code = $2 AND (ug.expires_at IS NULL OR ug.expires_at > now())))
		  AND ($3 = '' OR u.status = $3)
		  AND ($4 = '' OR u.id > $4::uuid)
		ORDER BY u.id LIMIT $5`
	rows, err := s.db.Query(ctx, q, likeEscape(f.Q), f.Group, f.Status, f.After, PageSize+1)
	if err != nil {
		return UserPage{}, fmt.Errorf("list users: %w", err)
	}
	users, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (UserSummary, error) {
		var u UserSummary
		err := r.Scan(&u.ID, &u.Email, &u.FullName, &u.Status, &u.Groups, &u.CreatedAt, &u.DisabledAt)
		return u, err
	})
	if err != nil {
		return UserPage{}, fmt.Errorf("list users: %w", err)
	}
	p := UserPage{Users: users}
	if len(users) > PageSize {
		p.Users = users[:PageSize]
		p.NextCursor = p.Users[PageSize-1].ID
	}
	if p.Users == nil {
		p.Users = []UserSummary{}
	}
	return p, nil
}

type UserMembership struct {
	GroupID   string     `json:"group_id"`
	Group     string     `json:"group"`
	Name      string     `json:"name"`
	ExpiresAt *time.Time `json:"expires_at"`
	Expired   bool       `json:"expired"` // kept until the expiry job removes it; grants nothing
	GrantedBy string     `json:"granted_by"`
	GrantedAt time.Time  `json:"granted_at"`
	Reason    string     `json:"reason"`
}

// Grant is one way a user holds a code: through a group and a role.
type Grant struct {
	Code  string `json:"code"`
	Kind  string `json:"kind"`
	Group string `json:"group"`
	Role  string `json:"role"`
}

type UserDetail struct {
	UserSummary
	Bio               string           `json:"bio"`
	PasswordChangedAt *time.Time       `json:"password_changed_at"`
	Memberships       []UserMembership `json:"memberships"`
	Access            []Grant          `json:"access"` // effective access (TRD §4.3), with where each code comes from
}

// User returns one user, their memberships and their effective access with
// its sources.
func (s *Store) User(ctx context.Context, id string) (UserDetail, error) {
	var d UserDetail
	err := s.db.QueryRow(ctx, `SELECT u.id::text, u.email, u.full_name, u.status, `+userGroups+`, u.created_at, u.disabled_at,
			u.bio, u.password_changed_at
		FROM users u WHERE u.id = $1`, id).
		Scan(&d.ID, &d.Email, &d.FullName, &d.Status, &d.Groups, &d.CreatedAt, &d.DisabledAt, &d.Bio, &d.PasswordChangedAt)
	if err := one(err, "user"); err != nil {
		return d, err
	}
	rows, err := s.db.Query(ctx, `SELECT g.id::text, g.code, g.name, ug.expires_at, ug.expires_at IS NOT NULL AND ug.expires_at <= now(),
			ug.granted_by, ug.granted_at, ug.reason
		FROM iam.user_groups ug JOIN iam.groups g ON g.id = ug.group_id
		WHERE ug.user_id = $1 ORDER BY g.code`, id)
	if err != nil {
		return d, fmt.Errorf("user memberships: %w", err)
	}
	if d.Memberships, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (UserMembership, error) {
		var m UserMembership
		err := r.Scan(&m.GroupID, &m.Group, &m.Name, &m.ExpiresAt, &m.Expired, &m.GrantedBy, &m.GrantedAt, &m.Reason)
		return m, err
	}); err != nil {
		return d, fmt.Errorf("user memberships: %w", err)
	}
	// The effective-access query (EffectiveAccess), keeping the path.
	rows, err = s.db.Query(ctx, `SELECT a.code, a.kind, g.code, r.code
		FROM iam.user_groups ug
		JOIN users u            ON u.id = ug.user_id
		JOIN iam.groups g       ON g.id = ug.group_id
		JOIN iam.group_roles gr ON gr.group_id = ug.group_id
		JOIN iam.roles r        ON r.id = gr.role_id
		JOIN iam.role_access ra ON ra.role_id = gr.role_id
		JOIN iam.access a       ON a.id = ra.access_id
		WHERE ug.user_id = $1
		  AND u.status = 'active'
		  AND (ug.expires_at IS NULL OR ug.expires_at > now())
		  AND a.retired_at IS NULL
		ORDER BY a.code, g.code, r.code`, id)
	if err != nil {
		return d, fmt.Errorf("user access: %w", err)
	}
	if d.Access, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Grant]); err != nil {
		return d, fmt.Errorf("user access: %w", err)
	}
	d.Memberships, d.Access = nonNil(d.Memberships), nonNil(d.Access)
	return d, nil
}

type GroupSummary struct {
	ID          string    `json:"id"`
	Code        string    `json:"code"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	CreatedBy   string    `json:"created_by"`
	CreatedAt   time.Time `json:"created_at"`
	Members     int       `json:"members"` // unexpired memberships
	Roles       []string  `json:"roles"`
}

const groupColumns = `g.id::text, g.code, g.name, g.description, g.created_by, g.created_at,
	(SELECT count(*) FROM iam.user_groups ug WHERE ug.group_id = g.id AND (ug.expires_at IS NULL OR ug.expires_at > now())),
	COALESCE((SELECT array_agg(r.code ORDER BY r.code) FROM iam.group_roles gr JOIN iam.roles r ON r.id = gr.role_id
		WHERE gr.group_id = g.id), '{}')`

func scanGroup(r pgx.Row) (GroupSummary, error) {
	var g GroupSummary
	err := r.Scan(&g.ID, &g.Code, &g.Name, &g.Description, &g.CreatedBy, &g.CreatedAt, &g.Members, &g.Roles)
	return g, err
}

func (s *Store) ListGroups(ctx context.Context) ([]GroupSummary, error) {
	rows, err := s.db.Query(ctx, `SELECT `+groupColumns+` FROM iam.groups g ORDER BY g.code`)
	if err != nil {
		return nil, fmt.Errorf("list groups: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (GroupSummary, error) { return scanGroup(r) })
	if err != nil {
		return nil, fmt.Errorf("list groups: %w", err)
	}
	return nonNil(out), nil
}

type GroupMember struct {
	UserID    string     `json:"user_id"`
	Email     string     `json:"email"`
	FullName  string     `json:"full_name"`
	Status    string     `json:"status"`
	ExpiresAt *time.Time `json:"expires_at"`
	Expired   bool       `json:"expired"`
	GrantedBy string     `json:"granted_by"`
	GrantedAt time.Time  `json:"granted_at"`
	Reason    string     `json:"reason"`
}

type RoleRef struct {
	ID         string    `json:"id"`
	Code       string    `json:"code"`
	Name       string    `json:"name"`
	Privileged bool      `json:"privileged"`
	GrantedBy  string    `json:"granted_by"`
	GrantedAt  time.Time `json:"granted_at"`
}

type GroupDetail struct {
	GroupSummary
	MemberList []GroupMember `json:"member_list"`
	RoleList   []RoleRef     `json:"role_list"`
}

func (s *Store) Group(ctx context.Context, id string) (GroupDetail, error) {
	var d GroupDetail
	var err error
	d.GroupSummary, err = scanGroup(s.db.QueryRow(ctx, `SELECT `+groupColumns+` FROM iam.groups g WHERE g.id = $1`, id))
	if err := one(err, "group"); err != nil {
		return d, err
	}
	rows, err := s.db.Query(ctx, `SELECT u.id::text, u.email, u.full_name, u.status, ug.expires_at,
			ug.expires_at IS NOT NULL AND ug.expires_at <= now(), ug.granted_by, ug.granted_at, ug.reason
		FROM iam.user_groups ug JOIN users u ON u.id = ug.user_id
		WHERE ug.group_id = $1 ORDER BY u.email`, id)
	if err != nil {
		return d, fmt.Errorf("group members: %w", err)
	}
	if d.MemberList, err = pgx.CollectRows(rows, pgx.RowToStructByPos[GroupMember]); err != nil {
		return d, fmt.Errorf("group members: %w", err)
	}
	rows, err = s.db.Query(ctx, `SELECT r.id::text, r.code, r.name, r.privileged, gr.granted_by, gr.granted_at
		FROM iam.group_roles gr JOIN iam.roles r ON r.id = gr.role_id
		WHERE gr.group_id = $1 ORDER BY r.code`, id)
	if err != nil {
		return d, fmt.Errorf("group roles: %w", err)
	}
	if d.RoleList, err = pgx.CollectRows(rows, pgx.RowToStructByPos[RoleRef]); err != nil {
		return d, fmt.Errorf("group roles: %w", err)
	}
	d.MemberList, d.RoleList = nonNil(d.MemberList), nonNil(d.RoleList)
	return d, nil
}

type RoleSummary struct {
	ID          string    `json:"id"`
	Code        string    `json:"code"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Privileged  bool      `json:"privileged"`
	CreatedBy   string    `json:"created_by"`
	CreatedAt   time.Time `json:"created_at"`
	Access      int       `json:"access"` // live entries granted
	Groups      []string  `json:"groups"`
}

const roleColumns = `r.id::text, r.code, r.name, r.description, r.privileged, r.created_by, r.created_at,
	(SELECT count(*) FROM iam.role_access ra JOIN iam.access a ON a.id = ra.access_id WHERE ra.role_id = r.id AND a.retired_at IS NULL),
	COALESCE((SELECT array_agg(g.code ORDER BY g.code) FROM iam.group_roles gr JOIN iam.groups g ON g.id = gr.group_id
		WHERE gr.role_id = r.id), '{}')`

func scanRole(r pgx.Row) (RoleSummary, error) {
	var x RoleSummary
	err := r.Scan(&x.ID, &x.Code, &x.Name, &x.Description, &x.Privileged, &x.CreatedBy, &x.CreatedAt, &x.Access, &x.Groups)
	return x, err
}

func (s *Store) ListRoles(ctx context.Context) ([]RoleSummary, error) {
	rows, err := s.db.Query(ctx, `SELECT `+roleColumns+` FROM iam.roles r ORDER BY r.code`)
	if err != nil {
		return nil, fmt.Errorf("list roles: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (RoleSummary, error) { return scanRole(r) })
	if err != nil {
		return nil, fmt.Errorf("list roles: %w", err)
	}
	return nonNil(out), nil
}

type AccessEntry struct {
	ID          string     `json:"id"`
	Code        string     `json:"code"`
	Kind        string     `json:"kind"`
	Service     string     `json:"service"`
	Method      *string    `json:"method"` // api only
	Path        string     `json:"path"`
	Description string     `json:"description"`
	RetiredAt   *time.Time `json:"retired_at"`
}

type RoleAccess struct {
	AccessEntry
	GrantedBy string    `json:"granted_by"`
	GrantedAt time.Time `json:"granted_at"`
}

type GroupRef struct {
	ID   string `json:"id"`
	Code string `json:"code"`
	Name string `json:"name"`
}

type RoleDetail struct {
	RoleSummary
	AccessList []RoleAccess `json:"access_list"`
	GroupList  []GroupRef   `json:"group_list"`
}

func (s *Store) Role(ctx context.Context, id string) (RoleDetail, error) {
	var d RoleDetail
	var err error
	d.RoleSummary, err = scanRole(s.db.QueryRow(ctx, `SELECT `+roleColumns+` FROM iam.roles r WHERE r.id = $1`, id))
	if err := one(err, "role"); err != nil {
		return d, err
	}
	rows, err := s.db.Query(ctx, `SELECT a.id::text, a.code, a.kind, a.service, a.method, a.path, a.description, a.retired_at,
			ra.granted_by, ra.granted_at
		FROM iam.role_access ra JOIN iam.access a ON a.id = ra.access_id
		WHERE ra.role_id = $1 ORDER BY a.code`, id)
	if err != nil {
		return d, fmt.Errorf("role access: %w", err)
	}
	if d.AccessList, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (RoleAccess, error) {
		var x RoleAccess
		err := r.Scan(&x.ID, &x.Code, &x.Kind, &x.Service, &x.Method, &x.Path, &x.Description, &x.RetiredAt, &x.GrantedBy, &x.GrantedAt)
		return x, err
	}); err != nil {
		return d, fmt.Errorf("role access: %w", err)
	}
	rows, err = s.db.Query(ctx, `SELECT g.id::text, g.code, g.name FROM iam.group_roles gr JOIN iam.groups g ON g.id = gr.group_id
		WHERE gr.role_id = $1 ORDER BY g.code`, id)
	if err != nil {
		return d, fmt.Errorf("role groups: %w", err)
	}
	if d.GroupList, err = pgx.CollectRows(rows, pgx.RowToStructByPos[GroupRef]); err != nil {
		return d, fmt.Errorf("role groups: %w", err)
	}
	d.AccessList, d.GroupList = nonNil(d.AccessList), nonNil(d.GroupList)
	return d, nil
}

// ListAccess returns the catalog as stored, retired entries included.
// kind and service filter when not "".
func (s *Store) ListAccess(ctx context.Context, kind, service string) ([]AccessEntry, error) {
	rows, err := s.db.Query(ctx, `SELECT id::text, code, kind, service, method, path, description, retired_at
		FROM iam.access WHERE ($1 = '' OR kind = $1) AND ($2 = '' OR service = $2) ORDER BY code`, kind, service)
	if err != nil {
		return nil, fmt.Errorf("list access: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[AccessEntry])
	if err != nil {
		return nil, fmt.Errorf("list access: %w", err)
	}
	return nonNil(out), nil
}

type AuditRow struct {
	ID          int64           `json:"id"`
	OccurredAt  time.Time       `json:"occurred_at"`
	ActorUserID *string         `json:"actor_user_id"`
	ActorKind   string          `json:"actor_kind"`
	ActorIP     *string         `json:"actor_ip"`
	UserAgent   *string         `json:"user_agent"`
	RequestID   *string         `json:"request_id"`
	Action      string          `json:"action"`
	TargetType  string          `json:"target_type"`
	TargetID    string          `json:"target_id"`
	Before      json.RawMessage `json:"before"`
	After       json.RawMessage `json:"after"`
	Reason      *string         `json:"reason"`
}

// AuditFilter narrows the audit log. Zero values don't filter.
type AuditFilter struct {
	ActorUserID string    // a user id
	ActorKind   string    // system, cli, anonymous or user
	Target      string    // target_id
	Action      string    // exact action
	From, To    time.Time // occurred_at in [From, To)
	Before      int64     // the cursor: ids below it
}

type AuditPage struct {
	Rows       []AuditRow `json:"rows"`
	NextCursor string     `json:"next_cursor,omitempty"`
}

// ListAudit returns a page of the audit log, newest (highest id) first.
func (s *Store) ListAudit(ctx context.Context, f AuditFilter) (AuditPage, error) {
	var from, to *time.Time
	if !f.From.IsZero() {
		from = &f.From
	}
	if !f.To.IsZero() {
		to = &f.To
	}
	rows, err := s.db.Query(ctx, `SELECT id, occurred_at, actor_user_id::text, actor_kind, host(actor_ip), user_agent, request_id,
			action, target_type, target_id, before, after, reason
		FROM iam.audit_log
		WHERE ($1 = '' OR actor_user_id = $1::uuid)
		  AND ($2 = '' OR actor_kind = $2)
		  AND ($3 = '' OR target_id = $3)
		  AND ($4 = '' OR action = $4)
		  AND ($5::timestamptz IS NULL OR occurred_at >= $5)
		  AND ($6::timestamptz IS NULL OR occurred_at < $6)
		  AND ($7 = 0 OR id < $7)
		ORDER BY id DESC LIMIT $8`,
		f.ActorUserID, f.ActorKind, f.Target, f.Action, from, to, f.Before, PageSize+1)
	if err != nil {
		return AuditPage{}, fmt.Errorf("list audit: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[AuditRow])
	if err != nil {
		return AuditPage{}, fmt.Errorf("list audit: %w", err)
	}
	p := AuditPage{Rows: nonNil(out)}
	if len(out) > PageSize {
		p.Rows = out[:PageSize]
		p.NextCursor = fmt.Sprint(p.Rows[PageSize-1].ID)
	}
	return p, nil
}

type MeUser struct {
	ID       string `json:"id"`
	Email    string `json:"email"`
	FullName string `json:"full_name"`
	Status   string `json:"status"`
}

type MeGroup struct {
	Code      string     `json:"code"`
	Name      string     `json:"name"`
	ExpiresAt *time.Time `json:"expires_at"`
}

// Me is what GET /api/v1/iam/me answers, but the session.
type Me struct {
	User   MeUser
	Groups []MeGroup
	Roles  []string
	API    []string // effective API codes
	Pages  []string // effective page codes
}

// Me returns userID's groups (unexpired), roles and effective access split
// by kind. A disabled user holds nothing.
func (s *Store) Me(ctx context.Context, userID string) (Me, error) {
	var m Me
	err := s.db.QueryRow(ctx, `SELECT id::text, email, full_name, status FROM users WHERE id = $1`, userID).
		Scan(&m.User.ID, &m.User.Email, &m.User.FullName, &m.User.Status)
	if err := one(err, "me"); err != nil {
		return m, err
	}
	rows, err := s.db.Query(ctx, `SELECT g.code, g.name, ug.expires_at
		FROM iam.user_groups ug JOIN iam.groups g ON g.id = ug.group_id
		WHERE ug.user_id = $1 AND (ug.expires_at IS NULL OR ug.expires_at > now()) ORDER BY g.code`, userID)
	if err != nil {
		return m, fmt.Errorf("me groups: %w", err)
	}
	if m.Groups, err = pgx.CollectRows(rows, pgx.RowToStructByPos[MeGroup]); err != nil {
		return m, fmt.Errorf("me groups: %w", err)
	}
	if m.Roles, err = strings_(ctx, s, `SELECT DISTINCT r.code
		FROM iam.user_groups ug
		JOIN users u            ON u.id = ug.user_id
		JOIN iam.group_roles gr ON gr.group_id = ug.group_id
		JOIN iam.roles r        ON r.id = gr.role_id
		WHERE ug.user_id = $1 AND u.status = 'active' AND (ug.expires_at IS NULL OR ug.expires_at > now())
		ORDER BY r.code`, userID); err != nil {
		return m, err
	}
	rows, err = s.db.Query(ctx, `SELECT DISTINCT a.code, a.kind
		FROM iam.user_groups ug
		JOIN users u            ON u.id = ug.user_id
		JOIN iam.group_roles gr ON gr.group_id = ug.group_id
		JOIN iam.role_access ra ON ra.role_id = gr.role_id
		JOIN iam.access a       ON a.id = ra.access_id
		WHERE ug.user_id = $1 AND u.status = 'active'
		  AND (ug.expires_at IS NULL OR ug.expires_at > now()) AND a.retired_at IS NULL
		ORDER BY a.code`, userID)
	if err != nil {
		return m, fmt.Errorf("me access: %w", err)
	}
	var code, kind string
	m.API, m.Pages = []string{}, []string{}
	if _, err := pgx.ForEachRow(rows, []any{&code, &kind}, func() error {
		if kind == "page" {
			m.Pages = append(m.Pages, code)
		} else {
			m.API = append(m.API, code)
		}
		return nil
	}); err != nil {
		return m, fmt.Errorf("me access: %w", err)
	}
	m.Groups, m.Roles = nonNil(m.Groups), nonNil(m.Roles)
	return m, nil
}

func strings_(ctx context.Context, s *Store, sql string, args ...any) ([]string, error) {
	return strings(ctx, s.db, "me roles", sql, args...)
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
