// Package reqctx holds what a request carries between middleware and
// handlers: the request ID, the authenticated user, the token hash and the
// access code the guard allowed. It also writes the uniform error envelope.
//
// It's a leaf package so that both internal/api and internal/iam/guard can
// use it: api registers the guard on its routes, so the guard can't import
// api.
package reqctx

import (
	"strings"

	"github.com/gin-gonic/gin"

	"fintech-ledger-playground/internal/logger"
)

// Gin context keys.
const (
	RequestIDKey = "request_id"
	UserIDKey    = "auth.user_id"
	TokenHashKey = "auth.token_hash"
	AccessKey    = "iam.access"
)

// SetUserID records the authenticated user for the rest of the request: the
// access log and every later log line carry user_id.
func SetUserID(c *gin.Context, userID string) {
	c.Set(UserIDKey, userID)
	ctx := c.Request.Context()
	c.Request = c.Request.WithContext(logger.WithContext(ctx, logger.FromContext(ctx).With("user_id", userID)))
}

// SetTokenHash records the SHA-256 of the request's bearer token (logout
// needs it). It is never logged.
func SetTokenHash(c *gin.Context, hash string) { c.Set(TokenHashKey, hash) }

// SetAccess records the access code the guard allowed the request with. The
// access log adds it as field access.
func SetAccess(c *gin.Context, code string) { c.Set(AccessKey, code) }

// Access returns the code set by SetAccess, or "".
func Access(c *gin.Context) string { return c.GetString(AccessKey) }

type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id,omitempty"`
}

// Abort writes the uniform JSON error and stops the handler chain.
func Abort(c *gin.Context, status int, code, msg string) {
	c.AbortWithStatusJSON(status, errorBody{Error: errorDetail{
		Code:      code,
		Message:   msg,
		RequestID: c.GetString(RequestIDKey),
	}})
}

// BearerToken returns the token of an "Authorization: Bearer <token>" header
// (the scheme is case-insensitive).
func BearerToken(h string) (string, bool) {
	const prefix = "bearer "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return "", false
	}
	t := strings.TrimSpace(h[len(prefix):])
	return t, t != ""
}
