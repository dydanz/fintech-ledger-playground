package console

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"fintech-ledger-playground/internal/api"
	"fintech-ledger-playground/internal/logger"
)

// Access control (spec/2026-11-10 Web Console Design D§7.5). The Host check
// is here: each refusal is one console.access event (C1). Sessions and
// access codes are checked by the guard (internal/iam/guard), which logs
// iam.authz.

// allowHosts serves only requests whose Host header is in the list (case
// insensitive). The health checks are exempt: they're served before this
// runs, and they reveal nothing.
func allowHosts(hosts []string) gin.HandlerFunc {
	allowed := map[string]bool{}
	for _, h := range hosts {
		allowed[strings.ToLower(strings.TrimSpace(h))] = true
	}
	return func(c *gin.Context) {
		if p := c.Request.URL.Path; p == "/healthz" || p == "/readyz" || allowed[strings.ToLower(c.Request.Host)] {
			c.Next()
			return
		}
		// The host the caller sent is not logged: it's caller-supplied text.
		deny(c, http.StatusForbidden, "host_not_allowed", "this console only answers on its own address", "host_not_allowed")
	}
}

func deny(c *gin.Context, status int, code, msg, reason string) {
	ctx := c.Request.Context()
	logger.FromContext(ctx).WarnContext(ctx, "console access refused", "event", "console.access", "outcome", "denied", "reason", reason)
	api.AbortError(c, status, code, msg)
}
