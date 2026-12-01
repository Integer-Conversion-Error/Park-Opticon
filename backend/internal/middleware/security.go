package middleware

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jmoiron/sqlx"
	"github.com/solace-esadnkaya/parkopticon-backend/internal/config"
)

const requestIDHeader = "X-Request-ID"

// postgresRateLimiter applies the same quota across all API processes. The
// database clock defines each window, and an atomic upsert prevents races.
type postgresRateLimiter struct{ db *sqlx.DB }

func (l postgresRateLimiter) allow(ctx context.Context, key string, limit int, window time.Duration) (bool, time.Duration, error) {
	hash := sha256.Sum256([]byte(key))
	var count int
	var remaining float64
	err := l.db.QueryRowContext(ctx, `
		INSERT INTO request_rate_limits (key_hash, window_started_at, expires_at, request_count)
		VALUES ($1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP + ($2 * INTERVAL '1 second'), 1)
		ON CONFLICT (key_hash) DO UPDATE SET
			window_started_at = CASE WHEN request_rate_limits.expires_at <= CURRENT_TIMESTAMP THEN CURRENT_TIMESTAMP ELSE request_rate_limits.window_started_at END,
			expires_at = CASE WHEN request_rate_limits.expires_at <= CURRENT_TIMESTAMP THEN CURRENT_TIMESTAMP + ($2 * INTERVAL '1 second') ELSE request_rate_limits.expires_at END,
			request_count = CASE WHEN request_rate_limits.expires_at <= CURRENT_TIMESTAMP THEN 1 ELSE LEAST(request_rate_limits.request_count + 1, $3 + 1) END
		RETURNING request_count, EXTRACT(EPOCH FROM (expires_at - CURRENT_TIMESTAMP))`,
		hex.EncodeToString(hash[:]), window.Seconds(), limit).Scan(&count, &remaining)
	return count <= limit, time.Duration(remaining * float64(time.Second)), err
}

func RequestSecurity(cfg *config.Config, db *sqlx.DB) gin.HandlerFunc {
	limiter := postgresRateLimiter{db: db}

	return func(c *gin.Context) {
		requestID := strings.TrimSpace(c.GetHeader(requestIDHeader))
		if len(requestID) == 0 || len(requestID) > 128 || strings.ContainsAny(requestID, "\r\n") {
			requestID = newRequestID()
		}
		c.Set("request_id", requestID)
		c.Header(requestIDHeader, requestID)

		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("X-Frame-Options", "DENY")
		c.Header("Referrer-Policy", "no-referrer")
		c.Header("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		c.Header("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'")
		c.Header("Cache-Control", "no-store")
		if cfg.Server.Env == "production" {
			c.Header("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}

		if c.Request.Body != nil {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, cfg.Server.MaxBodyBytes)
		}

		// Health checks have their own database probe and should not consume a
		// client's normal quota or fail due to the rate-limiter table.
		if c.Request.URL.Path == "/health" {
			c.Next()
			return
		}
		limit, window := rateLimitForRequest(c, cfg)
		key := c.ClientIP() + ":" + rateLimitBucket(c)
		ctx, cancel := context.WithTimeout(c.Request.Context(), time.Second)
		allowed, retryAfter, err := limiter.allow(ctx, key, limit, window)
		cancel()
		if err != nil {
			log.Printf("rate limiter unavailable: %v", err)
			Error(c, http.StatusServiceUnavailable, "rate_limit_unavailable", "Service temporarily unavailable")
			c.Abort()
			return
		}
		if !allowed {
			seconds := int(math.Ceil(retryAfter.Seconds()))
			if seconds < 1 {
				seconds = 1
			}
			c.Header("Retry-After", fmt.Sprintf("%d", seconds))
			Error(c, http.StatusTooManyRequests, "rate_limited", "Too many requests")
			c.Abort()
			return
		}

		c.Next()
	}
}

func RequestLogger() gin.HandlerFunc {
	return func(c *gin.Context) {
		startedAt := time.Now()
		c.Next()
		log.Printf("http_request request_id=%s method=%s route=%s status=%d latency_ms=%d client=%s",
			c.GetString("request_id"), c.Request.Method, c.FullPath(), c.Writer.Status(),
			time.Since(startedAt).Milliseconds(), c.ClientIP())
	}
}

func rateLimitForRequest(c *gin.Context, cfg *config.Config) (int, time.Duration) {
	path := c.Request.URL.Path
	if strings.Contains(path, "/auth/") {
		return cfg.Security.AuthRequestsPerMinute, time.Minute
	}
	if strings.HasPrefix(path, "/api/v1/admin") {
		return cfg.Security.AdminRequestsPerMinute, time.Minute
	}
	if c.Request.Method == http.MethodPost && (strings.Contains(path, "/parking-spots") || strings.Contains(path, "/enforcement-alerts")) {
		return cfg.Security.ReportRequestsPerHour, time.Hour
	}
	return cfg.Security.DefaultRequestsPerMinute, time.Minute
}

func rateLimitBucket(c *gin.Context) string {
	path := c.Request.URL.Path
	switch {
	case strings.Contains(path, "/auth/"):
		return "auth"
	case strings.HasPrefix(path, "/api/v1/admin"):
		return "admin"
	case c.Request.Method == http.MethodPost && (strings.Contains(path, "/parking-spots") || strings.Contains(path, "/enforcement-alerts")):
		return "reports"
	default:
		return "default"
	}
}

func newRequestID() string {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err == nil {
		return hex.EncodeToString(bytes[:])
	}
	return fmt.Sprintf("%d", time.Now().UnixNano())
}
