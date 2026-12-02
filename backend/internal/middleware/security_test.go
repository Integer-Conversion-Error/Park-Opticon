package middleware

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jmoiron/sqlx"
	_ "github.com/lib/pq"
	"github.com/solace-esadnkaya/parkopticon-backend/internal/config"
)

func TestRateLimitClassifiesAuthAndAdmin(t *testing.T) {
	cfg := config.Load()
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest("POST", "/api/v1/auth/login", nil)
	limit, window := rateLimitForRequest(ctx, cfg)
	if limit != cfg.Security.AuthRequestsPerMinute || window != time.Minute {
		t.Fatalf("unexpected auth limit: %d %v", limit, window)
	}
	ctx.Request = httptest.NewRequest("GET", "/api/v1/admin/users", nil)
	limit, window = rateLimitForRequest(ctx, cfg)
	if limit != cfg.Security.AdminRequestsPerMinute || window != time.Minute {
		t.Fatalf("unexpected admin limit: %d %v", limit, window)
	}
}

func TestRateLimiterFailsClosedWhenDatabaseUnavailable(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := sqlx.Open("postgres", "postgres://localhost/unused?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	router := gin.New()
	router.Use(RequestSecurity(config.Load(), db))
	router.GET("/api/v1/test", func(c *gin.Context) { c.Status(200) })
	router.GET("/health", func(c *gin.Context) { c.Status(200) })
	for path, want := range map[string]int{"/api/v1/test": 503, "/health": 200} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest("GET", path, nil))
		if response.Code != want {
			t.Fatalf("%s: got %d, want %d", path, response.Code, want)
		}
	}
}
