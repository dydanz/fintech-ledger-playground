package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"fintech-ledger-playground/internal/iam/admin"
	"fintech-ledger-playground/internal/iam/store"
)

// The admin and self API under /api/v1/iam (spec/2026-12-05 TRD - IAM §8).
// Every change goes through admin.Service, which enforces the rules, keeps
// Redis in step and logs iam.change; the handlers only bind, map errors and
// answer. Reads change nothing and are in the access log only.

// IAMAdmin is admin.Service.
type IAMAdmin interface {
	AddMember(ctx context.Context, a admin.Actor, groupID, userID string, expiresAt *time.Time, reason string) (admin.Result, error)
	RemoveMember(ctx context.Context, a admin.Actor, groupID, userID, reason string) error
	AddGroupRole(ctx context.Context, a admin.Actor, groupID, roleID, reason string) (admin.Result, error)
	RemoveGroupRole(ctx context.Context, a admin.Actor, groupID, roleID, reason string) error
	AddRoleAccess(ctx context.Context, a admin.Actor, roleID, accessID, reason string) (admin.Result, error)
	RemoveRoleAccess(ctx context.Context, a admin.Actor, roleID, accessID, reason string) error
	CreateGroup(ctx context.Context, a admin.Actor, g store.Group, reason string) (store.Group, error)
	UpdateGroup(ctx context.Context, a admin.Actor, groupID string, u admin.Update, reason string) (store.Group, error)
	CreateRole(ctx context.Context, a admin.Actor, r store.Role, reason string) (store.Role, error)
	UpdateRole(ctx context.Context, a admin.Actor, roleID string, u admin.Update, reason string) (store.Role, error)
	DisableUser(ctx context.Context, a admin.Actor, userID, reason string) error
	EnableUser(ctx context.Context, a admin.Actor, userID, reason string) error
	RevokeSessions(ctx context.Context, a admin.Actor, userID, reason string) error
}

// IAMReader is the reads of store.Store.
type IAMReader interface {
	ListUsers(ctx context.Context, f store.UserFilter) (store.UserPage, error)
	User(ctx context.Context, id string) (store.UserDetail, error)
	ListGroups(ctx context.Context) ([]store.GroupSummary, error)
	Group(ctx context.Context, id string) (store.GroupDetail, error)
	ListRoles(ctx context.Context) ([]store.RoleSummary, error)
	Role(ctx context.Context, id string) (store.RoleDetail, error)
	ListAccess(ctx context.Context, kind, service string) ([]store.AccessEntry, error)
	ListAudit(ctx context.Context, f store.AuditFilter) (store.AuditPage, error)
	Me(ctx context.Context, userID string) (store.Me, error)
}

// SessionTTLs is session.RedisStore.TTLs.
type SessionTTLs interface {
	TTLs(ctx context.Context, tokenHash string) (session, idle time.Duration, err error)
}

// IAMDeps wires the /api/v1/iam routes.
type IAMDeps struct {
	Admin    IAMAdmin
	Reader   IAMReader
	Sessions SessionTTLs
}

type iamHandlers struct {
	IAMDeps
	now func() time.Time
}

func registerIAM(v1 *gin.RouterGroup, need func(string) gin.HandlerFunc, d IAMDeps) {
	h := &iamHandlers{IAMDeps: d, now: time.Now}
	iam := v1.Group("/iam")
	iam.GET("/me", need("iam.me.read"), h.me)

	users := iam.Group("/users")
	users.GET("", need("iam.users.list"), h.listUsers)
	users.GET("/:id", need("iam.users.get"), h.getUser)
	users.POST("/:id/disable", need("iam.users.disable"), h.userChange(IAMAdmin.DisableUser))
	users.POST("/:id/enable", need("iam.users.enable"), h.userChange(IAMAdmin.EnableUser))
	users.POST("/:id/sessions/revoke", need("iam.users.revoke_sessions"), h.userChange(IAMAdmin.RevokeSessions))

	groups := iam.Group("/groups")
	groups.GET("", need("iam.groups.list"), h.listGroups)
	groups.POST("", need("iam.groups.create"), h.createGroup)
	groups.GET("/:id", need("iam.groups.get"), h.getGroup)
	groups.PATCH("/:id", need("iam.groups.update"), h.updateGroup)
	groups.PUT("/:id/members/:user_id", need("iam.groups.members.put"), h.putMember)
	groups.DELETE("/:id/members/:user_id", need("iam.groups.members.delete"), h.unlink("user_id", IAMAdmin.RemoveMember))
	groups.PUT("/:id/roles/:role_id", need("iam.groups.roles.put"), h.link("role_id", IAMAdmin.AddGroupRole))
	groups.DELETE("/:id/roles/:role_id", need("iam.groups.roles.delete"), h.unlink("role_id", IAMAdmin.RemoveGroupRole))

	roles := iam.Group("/roles")
	roles.GET("", need("iam.roles.list"), h.listRoles)
	roles.POST("", need("iam.roles.create"), h.createRole)
	roles.GET("/:id", need("iam.roles.get"), h.getRole)
	roles.PATCH("/:id", need("iam.roles.update"), h.updateRole)
	roles.PUT("/:id/access/:access_id", need("iam.roles.access.put"), h.link("access_id", IAMAdmin.AddRoleAccess))
	roles.DELETE("/:id/access/:access_id", need("iam.roles.access.delete"), h.unlink("access_id", IAMAdmin.RemoveRoleAccess))

	iam.GET("/access", need("iam.access.list"), h.listAccess)
	iam.GET("/audit", need("iam.audit.list"), h.listAudit)
}

// iamFail maps the admin service's errors (plan M3.2). Store and Redis
// failures are 503: the service logged them; the access log gets the error.
func iamFail(c *gin.Context, err error) {
	switch {
	case errors.Is(err, admin.ErrReasonRequired):
		abortError(c, http.StatusBadRequest, "reason_required", "reason must be 10-500 characters")
	case errors.Is(err, admin.ErrInvalid):
		abortError(c, http.StatusBadRequest, "invalid_request", err.Error()) // only our own wording
	case errors.Is(err, admin.ErrSelfChange):
		abortError(c, http.StatusForbidden, "self_change", "nobody changes their own access")
	case errors.Is(err, admin.ErrNotFound):
		abortError(c, http.StatusNotFound, "not_found", "resource not found")
	case errors.Is(err, admin.ErrLastAdmin):
		abortError(c, http.StatusConflict, "last_admin", "iam-admins and super-admins must keep an active member")
	case errors.Is(err, admin.ErrConflict):
		abortError(c, http.StatusConflict, "conflict", "a group or role with that code exists")
	case errors.Is(err, admin.ErrUnavailable):
		_ = c.Error(err)
		abortError(c, http.StatusServiceUnavailable, "session_store_unavailable", "sessions temporarily unavailable; nothing was changed")
	default:
		_ = c.Error(err)
		abortError(c, http.StatusServiceUnavailable, "unavailable", "temporarily unavailable; try again")
	}
}

func (h *iamHandlers) actor(c *gin.Context) admin.Actor {
	return admin.Actor{UserID: c.GetString(ctxUserID), IP: ClientIP(c), UserAgent: c.Request.UserAgent(), RequestID: c.GetString(ctxRequestID)}
}

// bind reads an optional JSON body into req. A DELETE may carry its reason
// in the query instead (?reason=), for clients that drop DELETE bodies.
func bind(c *gin.Context, req any) bool {
	if err := c.ShouldBindJSON(req); err != nil && !errors.Is(err, io.EOF) {
		abortError(c, http.StatusBadRequest, "invalid_request", "request body must be a JSON object")
		return false
	}
	return true
}

type reasonRequest struct {
	Reason string `json:"reason"`
}

func reasonOf(c *gin.Context) (string, bool) {
	var req reasonRequest
	if !bind(c, &req) {
		return "", false
	}
	if req.Reason == "" {
		req.Reason = c.Query("reason")
	}
	return req.Reason, true
}

type changeResponse struct {
	Cache string `json:"cache"` // fresh, or stale: committed, logged-in users get it at their next login
}

func cacheState(r admin.Result) changeResponse {
	if r.CacheStale {
		return changeResponse{Cache: "stale"}
	}
	return changeResponse{Cache: "fresh"}
}

// --- self ---

type meSession struct {
	ExpiresAt     time.Time `json:"expires_at"`
	IdleExpiresAt time.Time `json:"idle_expires_at"`
}

type meAccess struct {
	API   []string `json:"api"`
	Pages []string `json:"pages"`
}

type meResponse struct {
	User    store.MeUser    `json:"user"`
	Groups  []store.MeGroup `json:"groups"`
	Roles   []string        `json:"roles"`
	Access  meAccess        `json:"access"`
	Session meSession       `json:"session"`
}

// GET /api/v1/iam/me: what the console builds its menu from.
func (h *iamHandlers) me(c *gin.Context) {
	ctx := c.Request.Context()
	m, err := h.Reader.Me(ctx, c.GetString(ctxUserID))
	if err != nil {
		iamFail(c, err)
		return
	}
	abs, idle, err := h.Sessions.TTLs(ctx, c.GetString(ctxTokenHash))
	if err != nil {
		iamFail(c, err)
		return
	}
	now := h.now().UTC()
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, meResponse{User: m.User, Groups: m.Groups, Roles: m.Roles,
		Access:  meAccess{API: m.API, Pages: m.Pages},
		Session: meSession{ExpiresAt: now.Add(abs).Truncate(time.Second), IdleExpiresAt: now.Add(idle).Truncate(time.Second)}})
}

// --- users ---

func (h *iamHandlers) listUsers(c *gin.Context) {
	f := store.UserFilter{Q: strings.TrimSpace(c.Query("q")), Group: c.Query("group"), Status: c.Query("status"), After: c.Query("cursor")}
	if f.Status != "" && f.Status != "active" && f.Status != "disabled" {
		abortError(c, http.StatusBadRequest, "invalid_request", "status must be active or disabled")
		return
	}
	if f.After != "" && uuid.Validate(f.After) != nil {
		abortError(c, http.StatusBadRequest, "invalid_request", "cursor is not valid")
		return
	}
	if len(f.Q) > 254 {
		abortError(c, http.StatusBadRequest, "invalid_request", "q is too long")
		return
	}
	p, err := h.Reader.ListUsers(c.Request.Context(), f)
	if err != nil {
		iamFail(c, err)
		return
	}
	c.JSON(http.StatusOK, p)
}

func (h *iamHandlers) getUser(c *gin.Context) {
	u, err := h.Reader.User(c.Request.Context(), c.Param("id"))
	if err != nil {
		iamFail(c, err)
		return
	}
	c.JSON(http.StatusOK, u)
}

func (h *iamHandlers) userChange(fn func(IAMAdmin, context.Context, admin.Actor, string, string) error) gin.HandlerFunc {
	return func(c *gin.Context) {
		reason, ok := reasonOf(c)
		if !ok {
			return
		}
		if err := fn(h.Admin, c.Request.Context(), h.actor(c), c.Param("id"), reason); err != nil {
			iamFail(c, err)
			return
		}
		c.Status(http.StatusNoContent)
	}
}

// --- groups and roles ---

func (h *iamHandlers) listGroups(c *gin.Context) {
	gs, err := h.Reader.ListGroups(c.Request.Context())
	if err != nil {
		iamFail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"groups": gs})
}

func (h *iamHandlers) getGroup(c *gin.Context) {
	g, err := h.Reader.Group(c.Request.Context(), c.Param("id"))
	if err != nil {
		iamFail(c, err)
		return
	}
	c.JSON(http.StatusOK, g)
}

func (h *iamHandlers) listRoles(c *gin.Context) {
	rs, err := h.Reader.ListRoles(c.Request.Context())
	if err != nil {
		iamFail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"roles": rs})
}

func (h *iamHandlers) getRole(c *gin.Context) {
	r, err := h.Reader.Role(c.Request.Context(), c.Param("id"))
	if err != nil {
		iamFail(c, err)
		return
	}
	c.JSON(http.StatusOK, r)
}

type createRequest struct {
	Code        string `json:"code"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Privileged  bool   `json:"privileged"` // roles only
	Reason      string `json:"reason"`
}

type updateRequest struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
	Reason      string  `json:"reason"`
}

type groupResponse struct {
	ID          string `json:"id"`
	Code        string `json:"code"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

type roleResponse struct {
	ID          string `json:"id"`
	Code        string `json:"code"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Privileged  bool   `json:"privileged"`
}

func (h *iamHandlers) createGroup(c *gin.Context) {
	var req createRequest
	if !bind(c, &req) {
		return
	}
	g, err := h.Admin.CreateGroup(c.Request.Context(), h.actor(c), store.Group{Code: req.Code, Name: req.Name, Description: req.Description}, req.Reason)
	if err != nil {
		iamFail(c, err)
		return
	}
	c.JSON(http.StatusCreated, groupResponse(g))
}

func (h *iamHandlers) updateGroup(c *gin.Context) {
	var req updateRequest
	if !bind(c, &req) {
		return
	}
	g, err := h.Admin.UpdateGroup(c.Request.Context(), h.actor(c), c.Param("id"), admin.Update{Name: req.Name, Description: req.Description}, req.Reason)
	if err != nil {
		iamFail(c, err)
		return
	}
	c.JSON(http.StatusOK, groupResponse(g))
}

func (h *iamHandlers) createRole(c *gin.Context) {
	var req createRequest
	if !bind(c, &req) {
		return
	}
	r, err := h.Admin.CreateRole(c.Request.Context(), h.actor(c),
		store.Role{Code: req.Code, Name: req.Name, Description: req.Description, Privileged: req.Privileged}, req.Reason)
	if err != nil {
		iamFail(c, err)
		return
	}
	c.JSON(http.StatusCreated, roleResponse(r))
}

func (h *iamHandlers) updateRole(c *gin.Context) {
	var req updateRequest
	if !bind(c, &req) {
		return
	}
	r, err := h.Admin.UpdateRole(c.Request.Context(), h.actor(c), c.Param("id"), admin.Update{Name: req.Name, Description: req.Description}, req.Reason)
	if err != nil {
		iamFail(c, err)
		return
	}
	c.JSON(http.StatusOK, roleResponse(r))
}

// --- links: memberships, a group's roles, a role's access ---

type memberRequest struct {
	ExpiresAt *time.Time `json:"expires_at"` // optional: in the future, at most 90 days away
	Reason    string     `json:"reason"`
}

// PUT /groups/:id/members/:user_id adds the member, or changes their expiry.
func (h *iamHandlers) putMember(c *gin.Context) {
	var req memberRequest
	if !bind(c, &req) {
		return
	}
	res, err := h.Admin.AddMember(c.Request.Context(), h.actor(c), c.Param("id"), c.Param("user_id"), req.ExpiresAt, req.Reason)
	if err != nil {
		iamFail(c, err)
		return
	}
	c.JSON(http.StatusOK, cacheState(res))
}

func (h *iamHandlers) link(param string, fn func(IAMAdmin, context.Context, admin.Actor, string, string, string) (admin.Result, error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		reason, ok := reasonOf(c)
		if !ok {
			return
		}
		res, err := fn(h.Admin, c.Request.Context(), h.actor(c), c.Param("id"), c.Param(param), reason)
		if err != nil {
			iamFail(c, err)
			return
		}
		c.JSON(http.StatusOK, cacheState(res))
	}
}

func (h *iamHandlers) unlink(param string, fn func(IAMAdmin, context.Context, admin.Actor, string, string, string) error) gin.HandlerFunc {
	return func(c *gin.Context) {
		reason, ok := reasonOf(c)
		if !ok {
			return
		}
		if err := fn(h.Admin, c.Request.Context(), h.actor(c), c.Param("id"), c.Param(param), reason); err != nil {
			iamFail(c, err)
			return
		}
		c.Status(http.StatusNoContent)
	}
}

// --- catalog and audit ---

func (h *iamHandlers) listAccess(c *gin.Context) {
	kind := c.Query("kind")
	if kind != "" && kind != "api" && kind != "page" {
		abortError(c, http.StatusBadRequest, "invalid_request", "kind must be api or page")
		return
	}
	es, err := h.Reader.ListAccess(c.Request.Context(), kind, c.Query("service"))
	if err != nil {
		iamFail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"access": es})
}

// actorKinds are the actors that aren't a user id in ?actor=.
var actorKinds = map[string]bool{"system": true, "cli": true, "anonymous": true}

// GET /audit: newest first, 100 a page; next_cursor goes back as ?cursor=.
func (h *iamHandlers) listAudit(c *gin.Context) {
	var f store.AuditFilter
	bad := func(msg string) { abortError(c, http.StatusBadRequest, "invalid_request", msg) }
	if a := c.Query("actor"); actorKinds[a] {
		f.ActorKind = a
	} else if a != "" {
		if uuid.Validate(a) != nil {
			bad("actor must be a user id, system, cli or anonymous")
			return
		}
		f.ActorUserID = a
	}
	f.Target, f.Action = c.Query("target"), c.Query("action")
	if len(f.Target) > 200 || len(f.Action) > 100 {
		bad("target or action is too long")
		return
	}
	for _, t := range []struct {
		name string
		dst  *time.Time
	}{{"from", &f.From}, {"to", &f.To}} {
		if v := c.Query(t.name); v != "" {
			ts, err := time.Parse(time.RFC3339, v)
			if err != nil {
				bad(t.name + " must be an RFC 3339 time")
				return
			}
			*t.dst = ts
		}
	}
	if v := c.Query("cursor"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			bad("cursor is not valid")
			return
		}
		f.Before = n
	}
	p, err := h.Reader.ListAudit(c.Request.Context(), f)
	if err != nil {
		iamFail(c, err)
		return
	}
	c.JSON(http.StatusOK, p)
}
