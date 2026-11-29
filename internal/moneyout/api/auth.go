package api

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	coreapi "fintech-ledger-playground/internal/api"
	"fintech-ledger-playground/internal/config"
	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/token"
)

const maxTokenLen = 512

// requireClient admits a caller whose bearer token hashes to a known
// MOM_CLIENTS entry. Rejections emit transfer.client_auth.
func requireClient(clients []config.MoneyOutClient) gin.HandlerFunc {
	return RequireClient(clients, "transfer.client_auth", "money-out-middleware")
}

// RequireClient admits a caller whose bearer token hashes to one of clients,
// and sets its id as the request's client id. Only hashes are held; the
// token is never logged. Rejections are 401s that emit event (denied,
// missing_token or invalid_token), with realm in WWW-Authenticate.
func RequireClient(clients []config.MoneyOutClient, event, realm string) gin.HandlerFunc {
	byHash := make(map[string]string, len(clients))
	for _, c := range clients {
		byHash[c.TokenHash] = c.ID
	}
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		deny := func(msg, reason string) {
			logger.FromContext(ctx).WarnContext(ctx, "client rejected",
				"event", event, "outcome", "denied", "reason", reason)
			c.Header("WWW-Authenticate", `Bearer realm="`+realm+`"`)
			coreapi.AbortError(c, http.StatusUnauthorized, "unauthorized", msg)
		}
		raw, ok := bearer(c.GetHeader("Authorization"))
		if !ok || len(raw) > maxTokenLen {
			deny("missing or malformed bearer token", "missing_token")
			return
		}
		id, ok := byHash[token.Hash(raw)]
		if !ok {
			deny("unknown client token", "invalid_token")
			return
		}
		c.Set(coreapi.ClientIDKey, id)
		c.Next()
	}
}

func bearer(h string) (string, bool) {
	const prefix = "bearer "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return "", false
	}
	t := strings.TrimSpace(h[len(prefix):])
	return t, t != ""
}
