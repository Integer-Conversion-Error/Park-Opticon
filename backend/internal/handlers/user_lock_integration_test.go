package handlers

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/solace-esadnkaya/parkopticon-backend/internal/auth"
	"github.com/solace-esadnkaya/parkopticon-backend/internal/testutil"
)

func waitForUserLock(t *testing.T, db *sqlx.DB, query string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var waiting bool
		if err := db.Get(&waiting, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE pid <> pg_backend_pid() AND datname = current_database() AND wait_event_type = 'Lock' AND position($1 in query) > 0)`, query); err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("request did not wait for the account lock")
}

func lockedUserRouter(userID uuid.UUID, version int64) *gin.Engine {
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("user_id", userID)
		c.Set("auth_version", version)
		c.Next()
	})
	return r
}

func TestAccountDeletionRejectsSessionRevokedWhileWaiting(t *testing.T) {
	db := testutil.OpenPostGIS(t)
	gin.SetMode(gin.TestMode)
	userID := testutil.User(t, db, 1000)
	proof, err := newOAuthNonce()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO oauth_link_reauth_tokens (user_id, token_hash, expires_at, purpose) VALUES ($1, $2, CURRENT_TIMESTAMP + INTERVAL '5 minutes', 'delete')`, userID, auth.HashToken(proof)); err != nil {
		t.Fatal(err)
	}
	blocker, err := db.Beginx()
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	var locked uuid.UUID
	if err = blocker.Get(&locked, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, userID); err != nil {
		t.Fatal(err)
	}
	r := lockedUserRouter(userID, 0)
	r.DELETE("/profile", (&AuthHandler{db: db}).DeleteAccount)
	body, _ := json.Marshal(map[string]string{"reauthentication_token": proof})
	req := httptest.NewRequest("DELETE", "/profile", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() { out := httptest.NewRecorder(); r.ServeHTTP(out, req); result <- out }()
	waitForUserLock(t, db, "SELECT id FROM users WHERE id = $1 FOR UPDATE")
	if _, err = blocker.Exec(`UPDATE users SET auth_version = auth_version + 1 WHERE id = $1`, userID); err != nil {
		t.Fatal(err)
	}
	if err = blocker.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case out := <-result:
		if out.Code != 401 {
			t.Fatalf("stale deletion: got %d, want 401: %s", out.Code, out.Body.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("deletion did not finish")
	}
	var intact bool
	if err = db.Get(&intact, `SELECT EXISTS (SELECT 1 FROM users WHERE id = $1) AND EXISTS (SELECT 1 FROM oauth_link_reauth_tokens WHERE user_id = $1 AND used_at IS NULL)`, userID); err != nil || !intact {
		t.Fatalf("stale deletion changed account or proof: %v", err)
	}
}

func TestEndSessionRejectsRevokedSessionAfterWaiting(t *testing.T) {
	db := testutil.OpenPostGIS(t)
	gin.SetMode(gin.TestMode)
	userID := testutil.User(t, db, 1000)
	sessionID := testutil.Session(t, db, userID, 43.64, -79.38)
	blocker, err := db.Beginx()
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	var locked uuid.UUID
	if err = blocker.Get(&locked, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, userID); err != nil {
		t.Fatal(err)
	}
	r := lockedUserRouter(userID, 0)
	r.PATCH("/parking-sessions/:id/end", NewParkingSessionHandler(db).End)
	req := httptest.NewRequest("PATCH", "/parking-sessions/"+sessionID.String()+"/end", bytes.NewBufferString(`{"share_open_spot":true}`))
	req.Header.Set("Content-Type", "application/json")
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() { out := httptest.NewRecorder(); r.ServeHTTP(out, req); result <- out }()
	waitForUserLock(t, db, "SELECT id, auth_version FROM users WHERE id = $1 AND is_active = true FOR SHARE")
	if _, err = blocker.Exec(`UPDATE users SET auth_version = auth_version + 1 WHERE id = $1`, userID); err != nil {
		t.Fatal(err)
	}
	if err = blocker.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case out := <-result:
		if out.Code != 401 {
			t.Fatalf("stale unpark: got %d, want 401: %s", out.Code, out.Body.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("unpark did not finish")
	}
	var unchanged bool
	if err = db.Get(&unchanged, `SELECT is_active FROM parking_sessions WHERE id = $1`, sessionID); err != nil || !unchanged {
		t.Fatalf("stale unpark changed session: %v", err)
	}
}
