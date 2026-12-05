package api

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"runtime/debug"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"fintech-ledger-playground/internal/api/reqctx"
	"fintech-ledger-playground/internal/logger"
)

const (
	ctxRequestID = reqctx.RequestIDKey
	ctxTraceID   = "trace_id"
	ctxUserID    = reqctx.UserIDKey
	ctxTokenHash = reqctx.TokenHashKey

	maxBodyBytes = 1 << 20
)

var (
	requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	// W3C traceparent: version-traceid-parentid-flags
	traceparentPattern = regexp.MustCompile(`^([0-9a-f]{2})-([0-9a-f]{32})-([0-9a-f]{16})-([0-9a-f]{2})$`)
)

// RequestContext assigns a request ID (honouring a sane inbound X-Request-ID)
// and W3C trace identifiers (honouring a valid inbound traceparent, otherwise
// generating new ones), echoes both as response headers, and attaches a
// request-scoped logger carrying those fields to the request context.
func RequestContext(base *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		reqID := c.GetHeader("X-Request-ID")
		if !requestIDPattern.MatchString(reqID) {
			reqID = randomHex(16)
		}
		c.Set(ctxRequestID, reqID)
		c.Header("X-Request-ID", reqID)

		traceID, spanID, flags, ok := parseTraceparent(c.GetHeader("traceparent"))
		if !ok {
			traceID, spanID, flags = randomHex(16), randomHex(8), "01"
		}
		c.Set(ctxTraceID, traceID)
		c.Header("traceparent", "00-"+traceID+"-"+spanID+"-"+flags)

		l := base.With(
			slog.String("request_id", reqID),
			slog.String("trace_id", traceID),
			slog.String("span_id", spanID),
		)
		c.Request = c.Request.WithContext(logger.WithContext(c.Request.Context(), l))
		c.Next()
	}
}

// parseTraceparent accepts a W3C traceparent header. Per the spec, version ff
// and all-zero trace or parent IDs are invalid.
func parseTraceparent(h string) (traceID, spanID, flags string, ok bool) {
	m := traceparentPattern.FindStringSubmatch(h)
	if m == nil || m[1] == "ff" || isAllZero(m[2]) || isAllZero(m[3]) {
		return "", "", "", false
	}
	return m[2], m[3], m[4], true
}

func isAllZero(s string) bool { return strings.Trim(s, "0") == "" }

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// AccessLog emits one structured record per request after it completes.
// The query string is deliberately not logged since it may carry secrets.
func AccessLog() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()

		status := c.Writer.Status()
		level := slog.LevelInfo
		switch {
		case status >= 500:
			level = slog.LevelError
		case status >= 400:
			level = slog.LevelWarn
		}

		attrs := []slog.Attr{
			slog.String("method", c.Request.Method),
			slog.String("path", c.Request.URL.Path),
			slog.String("route", c.FullPath()),
			slog.Int("status", status),
			slog.Float64("latency_ms", float64(time.Since(start).Microseconds())/1000),
			slog.String("client_ip", ClientIP(c)),
			slog.Int("response_bytes", max(c.Writer.Size(), 0)),
			slog.String("user_agent", c.Request.UserAgent()),
		}
		// user_id isn't added here: the guard puts it on the request's
		// logger, which this line is written through (#111: it was twice).
		// access is the code the guard allowed the request with.
		if code := reqctx.Access(c); code != "" {
			attrs = append(attrs, slog.String("access", code))
		}
		if cid := c.GetString(ctxClientID); cid != "" {
			attrs = append(attrs, slog.String("client_id", cid))
		}
		if len(c.Errors) > 0 {
			attrs = append(attrs, slog.String("error", c.Errors.String()))
		}

		ctx := c.Request.Context()
		logger.FromContext(ctx).LogAttrs(ctx, level, "http_request", attrs...)
	}
}

// Recovery converts panics into a logged 500 JSON response.
func Recovery() gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if r := recover(); r != nil {
				if err, ok := r.(error); ok && errors.Is(err, http.ErrAbortHandler) {
					panic(r)
				}
				ctx := c.Request.Context()
				logger.FromContext(ctx).ErrorContext(ctx, "panic recovered", "event", "app.panic", "outcome", "failure",
					"panic", r, "stack", string(debug.Stack()))
				abortError(c, http.StatusInternalServerError, "internal_error", "internal server error")
			}
		}()
		c.Next()
	}
}

// BodyLimit caps request bodies.
func BodyLimit(n int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Body != nil {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, n)
		}
		c.Next()
	}
}

func bearerToken(h string) (string, bool) { return reqctx.BearerToken(h) }
