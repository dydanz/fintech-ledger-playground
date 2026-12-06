package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"fintech-ledger-playground/internal/iam/guard"
	"fintech-ledger-playground/internal/service"
)

type Deps struct {
	Logger         *slog.Logger
	Auth           *service.AuthService
	Users          *service.UserService
	Guard          *guard.Guard                    // checks the session and access code of each protected route
	Ready          func(ctx context.Context) error // dependency check for /readyz
	TrustedProxies []string                        // nil: ignore X-Forwarded-For
	// ConsoleToken (CONSOLE_PROXY_TOKEN) is shared with ledger-console:
	// with it, the console's X-Console-Client-IP is the client address.
	// "" ignores those headers.
	ConsoleToken string
	// IAM serves the admin and self API under /api/v1/iam (TRD §8).
	IAM IAMDeps
}

func NewRouter(d Deps) (*gin.Engine, error) {
	if d.Guard == nil {
		return nil, errors.New("api: Guard is required")
	}
	if d.IAM.Admin == nil || d.IAM.Reader == nil || d.IAM.Sessions == nil {
		return nil, errors.New("api: IAM.Admin, IAM.Reader and IAM.Sessions are required")
	}
	r, err := newEngine(d.Logger, d.TrustedProxies, d.Ready)
	if err != nil {
		return nil, err
	}

	r.Use(ConsoleClientIP(d.ConsoleToken))

	h := &Handlers{auth: d.Auth, users: d.Users}
	need := d.Guard.Require

	// Each protected route names its access code (TRD §6.1); register and
	// login are public. TestIAMRoutesBehindTheGuard walks them all.
	v1 := r.Group("/api/v1", auditMeta)
	{
		auth := v1.Group("/auth")
		auth.POST("/register", h.Register)
		auth.POST("/login", h.Login)
		auth.POST("/logout", need("iam.session.logout"), h.Logout)

		users := v1.Group("/users")
		users.GET("/profile", need("iam.profile.read"), h.GetProfile)
		users.PUT("/profile", need("iam.profile.update"), h.UpdateProfile)
		users.PUT("/password", need("iam.password.change"), h.ChangePassword)

		registerIAM(v1, need, d.IAM)
	}

	return r, nil
}

// NewBaseEngine is newEngine for services outside this package
// (ledger-console): the same middleware, error envelope and health routes.
func NewBaseEngine(log *slog.Logger, trustedProxies []string, ready func(ctx context.Context) error) (*gin.Engine, error) {
	return newEngine(log, trustedProxies, ready)
}

// newEngine builds the base every service shares: the middleware chain,
// JSON 404/405, /healthz and /readyz (ready checks the dependencies).
func newEngine(log *slog.Logger, trustedProxies []string, ready func(ctx context.Context) error) (*gin.Engine, error) {
	r := gin.New()
	r.HandleMethodNotAllowed = true
	if err := r.SetTrustedProxies(trustedProxies); err != nil {
		return nil, err
	}

	r.Use(RequestContext(log), AccessLog(), Recovery(), BodyLimit(maxBodyBytes))

	r.NoRoute(func(c *gin.Context) { abortError(c, http.StatusNotFound, "not_found", "route not found") })
	r.NoMethod(func(c *gin.Context) {
		abortError(c, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
	})

	r.GET("/healthz", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"status": "ok"}) })
	r.GET("/readyz", func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()
		if err := ready(ctx); err != nil {
			_ = c.Error(err)
			abortError(c, http.StatusServiceUnavailable, "not_ready", "dependencies unavailable")
			return
		}
		c.JSON(http.StatusOK, gin.H{"status": "ready"})
	})
	return r, nil
}

// auditMeta puts the caller's address, user agent and request id on the
// request context, for the audit rows AuthService writes. It runs after
// ConsoleClientIP, so the address is the console's client when it relays.
func auditMeta(c *gin.Context) {
	c.Request = c.Request.WithContext(service.WithRequestMeta(c.Request.Context(), service.RequestMeta{
		ClientIP: ClientIP(c), UserAgent: c.Request.UserAgent(), RequestID: c.GetString(ctxRequestID)}))
	c.Next()
}
