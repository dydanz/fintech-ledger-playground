// Package api wires HTTP routing, middleware and handlers.
package api

import (
	"github.com/gin-gonic/gin"

	"fintech-ledger-playground/internal/api/reqctx"
)

// abortError writes a uniform JSON error and stops the handler chain.
func abortError(c *gin.Context, status int, code, msg string) { reqctx.Abort(c, status, code, msg) }

// AbortError is abortError for other packages that build on NewBaseEngine
// (ledger-console), so every service answers with the same envelope.
func AbortError(c *gin.Context, status int, code, msg string) { reqctx.Abort(c, status, code, msg) }
