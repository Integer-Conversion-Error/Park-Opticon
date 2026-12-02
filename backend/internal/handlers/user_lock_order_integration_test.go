package handlers

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/solace-esadnkaya/parkopticon-backend/internal/auth"
	"github.com/solace-esadnkaya/parkopticon-backend/internal/config"
	"github.com/solace-esadnkaya/parkopticon-backend/internal/testutil"
)

func waitForBlockedQuery(t *testing.T, db *sqlx.DB, fragment string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var count int
		if err := db.Get(&count, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND position($1 IN query) > 0`, fragment); err != nil {
			t.Fatal(err)
		}
		if count > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("request did not block on %q", fragment)
}

func TestRefreshAndPushLockUserBeforeDependentRows(t *testing.T) {
	db := testutil.OpenPostGIS(t)
	gin.SetMode(gin.TestMode)
	userID := testutil.User(t, db, 1000)
	cfg := config.Load()
	cfg.JWT.Secret = "lock-order-test-secret"
	cfg.JWT.AccessExpiry = 15 * time.Minute
	cfg.JWT.RefreshExpiry = time.Hour
	h := NewAuthHandler(db, cfg)
	refreshToken, err := auth.GenerateRefreshToken(userID, cfg.JWT.Secret, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var sessionID uuid.UUID
	if err := db.Get(&sessionID, `INSERT INTO user_sessions (user_id, refresh_token_hash, token_family_id, expires_at) VALUES ($1,$2,$3,CURRENT_TIMESTAMP + INTERVAL '1 hour') RETURNING id`, userID, auth.HashToken(refreshToken), uuid.New()); err != nil {
		t.Fatal(err)
	}
	var deviceID uuid.UUID
	if err := db.Get(&deviceID, `INSERT INTO user_devices (user_id, push_token) VALUES ($1, $2) RETURNING id`, userID, "ExpoPushToken["+uuid.NewString()+"]"); err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.POST("/refresh", h.Refresh)
	router.PATCH("/push", func(c *gin.Context) { c.Set("user_id", userID); c.Set("auth_version", int64(0)); h.UpdatePushToken(c) })

	for _, tc := range []struct {
		name, method, path, body, table, blockedQuery string
		id                                            uuid.UUID
		want                                          int
	}{
		{"refresh", http.MethodPost, "/refresh", `{"refresh_token":"` + refreshToken + `"}`, "user_sessions", "SELECT id FROM users WHERE id = $1 AND is_active = true FOR UPDATE", sessionID, http.StatusOK},
		{"push", http.MethodPatch, "/push", `{"push_token":null}`, "user_devices", "SELECT auth_version FROM users WHERE id = $1 AND is_active = true FOR UPDATE", deviceID, http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lock, err := db.Beginx()
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Rollback()
			if _, err := lock.Exec(`SELECT id FROM users WHERE id = $1 FOR UPDATE`, userID); err != nil {
				t.Fatal(err)
			}
			result := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				req := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body))
				req.Header.Set("Content-Type", "application/json")
				out := httptest.NewRecorder()
				router.ServeHTTP(out, req)
				result <- out
			}()
			waitForBlockedQuery(t, db, tc.blockedQuery)
			var lockedID uuid.UUID
			if err := lock.Get(&lockedID, `SELECT id FROM `+tc.table+` WHERE id = $1 FOR UPDATE NOWAIT`, tc.id); err != nil {
				t.Fatalf("%s locked a dependent row before the user: %v", tc.name, err)
			}
			if err := lock.Rollback(); err != nil {
				t.Fatal(err)
			}
			select {
			case out := <-result:
				if out.Code != tc.want {
					t.Fatalf("%s status %d, want %d: %s", tc.name, out.Code, tc.want, out.Body.String())
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("%s did not finish after user lock released", tc.name)
			}
		})
	}
}

// A sign-in that saw an identity before deletion must not create a new
// account when the owner disappears while it waits to acquire the user lock.
func TestOAuthSignInDoesNotRecreateDeletedIdentity(t *testing.T) {
	db := testutil.OpenPostGIS(t)
	gin.SetMode(gin.TestMode)
	userID := testutil.User(t, db, 1000)
	identity := &auth.SocialIdentity{Provider: "google", Subject: uuid.NewString(), Email: "oauth-race-" + uuid.NewString() + "@example.invalid"}
	if _, err := db.Exec(`INSERT INTO oauth_identities (user_id, provider, provider_subject) VALUES ($1, $2, $3)`, userID, identity.Provider, identity.Subject); err != nil {
		t.Fatal(err)
	}
	cfg := config.Load()
	cfg.JWT.Secret = "oauth-deletion-race-test-secret"
	h := NewAuthHandler(db, cfg)
	h.oidc = &fakeIdentityVerifier{identity: identity}
	router := gin.New()
	router.POST("/sign-in", h.OAuthSignIn)

	deletion, err := db.Beginx()
	if err != nil {
		t.Fatal(err)
	}
	defer deletion.Rollback()
	if _, err := deletion.Exec(`SELECT id FROM users WHERE id = $1 FOR UPDATE`, userID); err != nil {
		t.Fatal(err)
	}
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/sign-in", bytes.NewBufferString(`{"provider":"google","authorization_code":"code"}`))
		req.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		router.ServeHTTP(out, req)
		result <- out
	}()
	waitForBlockedQuery(t, db, "SELECT id FROM users WHERE id = $1 FOR UPDATE")
	if _, err := deletion.Exec(`DELETE FROM users WHERE id = $1`, userID); err != nil {
		t.Fatal(err)
	}
	if err := deletion.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case out := <-result:
		if out.Code != http.StatusConflict || !strings.Contains(out.Body.String(), "social_sign_in_retry") {
			t.Fatalf("sign-in status %d: %s", out.Code, out.Body.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("sign-in did not complete after deletion")
	}
	var count int
	if err := db.Get(&count, `SELECT count(*) FROM users WHERE email = $1`, identity.Email); err != nil || count != 0 {
		t.Fatalf("deleted identity recreated an account: count=%d err=%v", count, err)
	}
}
