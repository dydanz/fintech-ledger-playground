// Package guard checks every protected request against Redis
// (spec/2026-12-05 TRD - IAM §6.2): the session, its idle key and the
// route's access code in one round trip, with no PostgreSQL and no call to
// iam-api. It fails closed: when Redis can't answer, the request is refused.
package guard

import (
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"fintech-ledger-playground/internal/api/reqctx"
	"fintech-ledger-playground/internal/iam/access"
	"fintech-ledger-playground/internal/iam/catalog"
	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/session"
	"fintech-ledger-playground/internal/token"
)

//go:embed guard.lua
var script string

var check = redis.NewScript(script)

// The script's statuses.
const (
	noSession   = 0
	idleExpired = 1
	notGranted  = 2
	allowed     = 3
	noAccessSet = 4
)

// refreshEvery is the most often a session's idle key is rewritten.
const refreshEvery = time.Minute

// The realm stays auth-api, as the Auth middleware sent it, so clients that
// match on it keep working.
const (
	challenge        = `Bearer realm="auth-api"`
	challengeInvalid = `Bearer realm="auth-api", error="invalid_token"`
)

type Guard struct {
	rdb  redis.UniversalClient
	idle time.Duration
}

// New returns a guard with the sessions' idle timeout (session.IdleTimeout).
func New(rdb redis.UniversalClient) *Guard { return &Guard{rdb: rdb, idle: session.IdleTimeout} }

// Require returns the middleware for a route that needs code. It panics at
// registration if code isn't an API entry of the catalog, so a route can't
// ship with a typo or a page code.
//
// Every refusal or failure is one iam.authz event; an allowed request is
// only in the access log, which gets user_id and access.
func (g *Guard) Require(code string) gin.HandlerFunc {
	if e, ok := catalog.Lookup(code); !ok || e.Kind != catalog.API {
		panic(fmt.Sprintf("guard: %q is not an API entry of the catalog", code))
	}
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		log := logger.FromContext(ctx)
		denied := func(reason string, attrs ...any) {
			log.WarnContext(ctx, "request refused", append([]any{"event", "iam.authz", "outcome", "denied",
				"reason", reason, "access", code}, attrs...)...)
		}

		raw, ok := reqctx.BearerToken(c.GetHeader("Authorization"))
		if !ok || !token.WellFormed(raw) {
			if ok {
				denied("malformed_token")
			} else {
				denied("missing_token")
			}
			c.Header("WWW-Authenticate", challenge)
			reqctx.Abort(c, http.StatusUnauthorized, "unauthorized", "missing or malformed bearer token")
			return
		}

		hash := token.Hash(raw)
		status, userID, err := g.check(c, hash, code)
		if err != nil {
			log.ErrorContext(ctx, "access check failed", "event", "iam.authz", "outcome", "failure",
				"reason", "session_store_error", "access", code, "error", err)
			_ = c.Error(err)
			reqctx.Abort(c, http.StatusServiceUnavailable, "session_store_unavailable", "authentication temporarily unavailable")
			return
		}

		switch status {
		case allowed:
			reqctx.SetUserID(c, userID)
			reqctx.SetTokenHash(c, hash)
			reqctx.SetAccess(c, code)
			c.Next()
		case notGranted:
			denied("not_granted", "user_id", userID)
			reqctx.Abort(c, http.StatusForbidden, "forbidden", "you don't have access to this")
		default:
			reason := map[int64]string{noSession: "invalid_or_expired", idleExpired: "idle_timeout", noAccessSet: "no_access_set"}[status]
			var attrs []any
			if userID != "" {
				attrs = append(attrs, "user_id", userID)
			}
			denied(reason, attrs...)
			c.Header("WWW-Authenticate", challengeInvalid)
			reqctx.Abort(c, http.StatusUnauthorized, "invalid_token", "token is invalid or expired")
		}
	}
}

// check runs the script. Any reply it doesn't recognise is an error, so the
// request is refused rather than let through.
func (g *Guard) check(c *gin.Context, hash, code string) (int64, string, error) {
	res, err := check.Run(c.Request.Context(), g.rdb, nil, // keys as ARGV: see guard.lua
		session.KeyPrefix+hash, session.IdlePrefix+hash,
		access.KeyPrefix, code, g.idle.Milliseconds(), (g.idle - refreshEvery).Milliseconds()).Slice()
	if err != nil {
		return 0, "", fmt.Errorf("redis guard: %w", err)
	}
	if len(res) != 2 {
		return 0, "", errors.New("redis guard: unexpected reply")
	}
	status, ok1 := res[0].(int64)
	userID, ok2 := res[1].(string)
	if !ok1 || !ok2 || status < noSession || status > noAccessSet {
		return 0, "", fmt.Errorf("redis guard: unexpected reply %v", res)
	}
	return status, userID, nil
}

// Access returns the code the guard allowed this request with, or "".
func Access(c *gin.Context) string { return reqctx.Access(c) }
