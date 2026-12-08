package api

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"fintech-ledger-playground/internal/repository"
	"fintech-ledger-playground/internal/service"
)

type Handlers struct {
	auth  *service.AuthService
	users *service.UserService
}

type credentialsRequest struct {
	Email    string `json:"email" binding:"required,email,max=254"`
	Password string `json:"password" binding:"required"`
}

type userResponse struct {
	ID        string    `json:"id"`
	Email     string    `json:"email"`
	FullName  string    `json:"full_name"`
	Bio       string    `json:"bio"`
	Groups    []string  `json:"groups"` // codes of the user's groups (IAM M2.4; replaced role)
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func toUserResponse(u repository.User) userResponse {
	groups := u.Groups
	if groups == nil {
		groups = []string{} // [] in JSON, never null
	}
	return userResponse{ID: u.ID, Email: u.Email, FullName: u.FullName, Bio: u.Bio, Groups: groups, CreatedAt: u.CreatedAt, UpdatedAt: u.UpdatedAt}
}

// POST /api/v1/auth/register
func (h *Handlers) Register(c *gin.Context) {
	var req credentialsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		abortError(c, http.StatusBadRequest, "invalid_request", "a valid email and password are required")
		return
	}
	u, err := h.auth.Register(c.Request.Context(), req.Email, req.Password)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusCreated, toUserResponse(u))
}

type loginResponse struct {
	AccessToken string    `json:"access_token"`
	TokenType   string    `json:"token_type"`
	ExpiresIn   int       `json:"expires_in"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// POST /api/v1/auth/login
func (h *Handlers) Login(c *gin.Context) {
	var req credentialsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		abortError(c, http.StatusBadRequest, "invalid_request", "a valid email and password are required")
		return
	}
	// The address and user agent come from the context (auditMeta).
	res, err := h.auth.Login(c.Request.Context(), service.LoginInput{Email: req.Email, Password: req.Password})
	if err != nil {
		h.fail(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, loginResponse{
		AccessToken: res.Token,
		TokenType:   "Bearer",
		ExpiresIn:   int(res.ExpiresIn.Seconds()),
		ExpiresAt:   res.ExpiresAt.UTC(),
	})
}

// POST /api/v1/auth/logout
func (h *Handlers) Logout(c *gin.Context) {
	if err := h.auth.Logout(c.Request.Context(), c.GetString(ctxTokenHash), c.GetString(ctxUserID)); err != nil {
		h.fail(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// GET /api/v1/users/profile
func (h *Handlers) GetProfile(c *gin.Context) {
	u, err := h.users.GetProfile(c.Request.Context(), c.GetString(ctxUserID))
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, toUserResponse(u))
}

type profileRequest struct {
	FullName *string `json:"full_name"`
	Bio      *string `json:"bio"`
}

// PUT /api/v1/users/profile
func (h *Handlers) UpdateProfile(c *gin.Context) {
	var req profileRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		abortError(c, http.StatusBadRequest, "invalid_request", "request body must be a JSON object")
		return
	}
	u, err := h.users.UpdateProfile(c.Request.Context(), c.GetString(ctxUserID),
		repository.ProfileUpdate{FullName: req.FullName, Bio: req.Bio})
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, toUserResponse(u))
}

type passwordRequest struct {
	CurrentPassword string `json:"current_password" binding:"required"`
	NewPassword     string `json:"new_password" binding:"required"`
}

// PUT /api/v1/users/password. Every session of the user ends, including
// this one: the client logs in again with the new password.
func (h *Handlers) ChangePassword(c *gin.Context) {
	var req passwordRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		abortError(c, http.StatusBadRequest, "invalid_request", "current_password and new_password are required")
		return
	}
	if err := h.auth.ChangePassword(c.Request.Context(), c.GetString(ctxUserID), req.CurrentPassword, req.NewPassword); err != nil {
		h.fail(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// fail maps domain errors to HTTP responses. Unexpected errors are attached
// to the Gin context so the access log records them, and are never echoed.
func (h *Handlers) fail(c *gin.Context, err error) {
	var ve *service.ValidationError
	var tooMany *service.TooManyAttemptsError
	switch {
	case errors.As(err, &tooMany):
		secs := int(math.Ceil(tooMany.RetryAfter.Seconds()))
		if secs < 1 {
			secs = 1
		}
		c.Header("Retry-After", strconv.Itoa(secs))
		abortError(c, http.StatusTooManyRequests, "too_many_attempts", "too many failed logins from this address; try again later")
	case errors.As(err, &ve):
		abortError(c, http.StatusBadRequest, "invalid_request", ve.Msg)
	case errors.Is(err, service.ErrInvalidCredentials):
		abortError(c, http.StatusUnauthorized, "invalid_credentials", "invalid email or password")
	case errors.Is(err, service.ErrWrongPassword):
		abortError(c, http.StatusForbidden, "invalid_credentials", "current password is incorrect")
	case errors.Is(err, service.ErrSessionStore):
		_ = c.Error(err)
		abortError(c, http.StatusServiceUnavailable, "session_store_unavailable", "sessions temporarily unavailable; the password was not changed")
	case errors.Is(err, service.ErrEmailTaken):
		abortError(c, http.StatusConflict, "email_taken", "email is already registered")
	case errors.Is(err, repository.ErrNotFound):
		abortError(c, http.StatusNotFound, "not_found", "resource not found")
	default:
		_ = c.Error(err)
		abortError(c, http.StatusInternalServerError, "internal_error", "internal server error")
	}
}
