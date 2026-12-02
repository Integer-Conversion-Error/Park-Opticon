package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/solace-esadnkaya/parkopticon-backend/internal/auth"
	"github.com/solace-esadnkaya/parkopticon-backend/internal/config"
	"github.com/solace-esadnkaya/parkopticon-backend/internal/mfa"
	"github.com/solace-esadnkaya/parkopticon-backend/internal/middleware"
	"github.com/solace-esadnkaya/parkopticon-backend/internal/testutil"
)

type fakeResetSender struct{ codes chan string }

func (*fakeResetSender) configured() bool { return true }
func (s *fakeResetSender) send(_ context.Context, _ string, code string) error {
	s.codes <- code
	return nil
}

func lifecycleCall(t *testing.T, r http.Handler, method, path, token string, body any, status int) map[string]any {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	out := httptest.NewRecorder()
	r.ServeHTTP(out, req)
	if out.Code != status {
		t.Fatalf("%s %s: got %d want %d: %s", method, path, out.Code, status, out.Body.String())
	}
	result := map[string]any{}
	if out.Body.Len() > 0 {
		if err = json.Unmarshal(out.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
	}
	return result
}
func lifecycleString(t *testing.T, result map[string]any, name string) string {
	t.Helper()
	s, ok := result[name].(string)
	if !ok || s == "" {
		t.Fatalf("missing %s", name)
	}
	return s
}

func TestAccountLifecycleIntegration(t *testing.T) {
	db := testutil.OpenPostGIS(t)
	gin.SetMode(gin.TestMode)
	cfg := config.Load()
	cfg.JWT.Secret = "account-lifecycle-test-secret"
	cfg.JWT.AccessExpiry = 15 * time.Minute
	cfg.JWT.RefreshExpiry = time.Hour
	h := NewAuthHandler(db, cfg)
	sender := &fakeResetSender{codes: make(chan string, 4)}
	h.emailSender = sender
	r := gin.New()
	r.POST("/register", h.Register)
	r.POST("/login", h.Login)
	r.POST("/refresh", h.Refresh)
	r.POST("/reset", h.RequestPasswordReset)
	r.POST("/confirm", h.ConfirmPasswordReset)
	protected := r.Group("/")
	protected.Use(middleware.AuthMiddleware(cfg, db))
	protected.GET("/profile", h.GetProfile)
	protected.POST("/reauth", h.ReauthenticateForOAuthLink)
	protected.POST("/logout-all", h.LogoutAll)
	protected.DELETE("/profile", h.DeleteAccount)
	name := "acct" + uuid.NewString()[:12]
	email := name + "@example.invalid"
	first := lifecycleCall(t, r, "POST", "/register", "", map[string]any{"email": email, "username": name, "password": "initial-password"}, 201)
	userID := first["user"].(map[string]any)["id"].(string)
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM users WHERE id = $1`, userID) })
	token, refresh := lifecycleString(t, first, "access_token"), lifecycleString(t, first, "refresh_token")
	peer := lifecycleCall(t, r, "POST", "/login", "", map[string]any{"email": email, "password": "initial-password"}, 200)
	otherToken := lifecycleString(t, peer, "access_token")
	start := time.Now()
	missing := lifecycleCall(t, r, "POST", "/reset", "", map[string]any{"email": "missing@example.invalid"}, 202)
	if time.Since(start) < 300*time.Millisecond {
		t.Fatal("unknown account response was not padded")
	}
	start = time.Now()
	found := lifecycleCall(t, r, "POST", "/reset", "", map[string]any{"email": email}, 202)
	if time.Since(start) < 300*time.Millisecond {
		t.Fatal("known account response was not padded")
	}
	if missing["message"] != found["message"] {
		t.Fatal("reset response discloses account existence")
	}
	var code string
	select {
	case code = <-sender.codes:
	case <-time.After(time.Second):
		t.Fatal("reset email not sent")
	}
	if _, err := db.Exec(`UPDATE account_tokens SET expires_at = CURRENT_TIMESTAMP - INTERVAL '1 second' WHERE token_hash = $1`, auth.HashToken(code)); err != nil {
		t.Fatal(err)
	}
	lifecycleCall(t, r, "POST", "/confirm", "", map[string]any{"code": code, "password": "replacement-password"}, 400)
	lifecycleCall(t, r, "POST", "/reset", "", map[string]any{"email": email}, 202)
	select {
	case code = <-sender.codes:
	case <-time.After(time.Second):
		t.Fatal("reset email not sent")
	}
	secret, err := mfa.GenerateSecret()
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := mfa.EncryptSecret(secret, cfg.JWT.Secret)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE users SET mfa_enabled = true, mfa_secret_encrypted = $2 WHERE id = $1`, userID, encrypted); err != nil {
		t.Fatal(err)
	}
	lifecycleCall(t, r, "POST", "/confirm", "", map[string]any{"code": code, "password": "replacement-password"}, 428)
	mfaCode, err := mfa.Code(secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	lifecycleCall(t, r, "POST", "/confirm", "", map[string]any{"code": code, "password": "replacement-password", "mfa_code": mfaCode}, 204)
	lifecycleCall(t, r, "POST", "/confirm", "", map[string]any{"code": code, "password": "replacement-password"}, 400)
	lifecycleCall(t, r, "GET", "/profile", token, nil, 401)
	lifecycleCall(t, r, "GET", "/profile", otherToken, nil, 401)
	lifecycleCall(t, r, "POST", "/refresh", "", map[string]any{"refresh_token": refresh}, 401)
	lifecycleCall(t, r, "POST", "/login", "", map[string]any{"email": email, "password": "initial-password"}, 401)
	loggedIn := lifecycleCall(t, r, "POST", "/login", "", map[string]any{"email": email, "password": "replacement-password"}, 200)
	token = lifecycleString(t, loggedIn, "access_token")
	var oldVersion int64
	if err := db.Get(&oldVersion, `SELECT auth_version FROM users WHERE id = $1`, userID); err != nil {
		t.Fatal(err)
	}
	lifecycleCall(t, r, "POST", "/logout-all", token, nil, 204)
	lifecycleCall(t, r, "GET", "/profile", token, nil, 401)
	// A password login that validated before logout must not insert a new
	// refresh session after logout increments the version.
	requestContext, _ := gin.CreateTestContext(httptest.NewRecorder())
	requestContext.Request = httptest.NewRequest("POST", "/login", nil)
	staleRefresh, err := auth.GenerateRefreshToken(uuid.MustParse(userID), cfg.JWT.Secret, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.storeRefreshSession(requestContext, uuid.MustParse(userID), staleRefresh, oldVersion); err == nil {
		t.Fatal("stale login stored a refresh session")
	}
	loggedIn = lifecycleCall(t, r, "POST", "/login", "", map[string]any{"email": email, "password": "replacement-password"}, 200)
	token = lifecycleString(t, loggedIn, "access_token")
	report := testutil.Report(t, db, "enforcement", uuid.MustParse(userID), 43.64, -79.38, 0)
	spot := testutil.Report(t, db, "parking", uuid.MustParse(userID), 43.64, -79.38, 5)
	otherUser := testutil.User(t, db, 1000)
	otherReport := testutil.Report(t, db, "enforcement", otherUser, 43.64, -79.38, 10)
	if _, err := db.Exec(`UPDATE enforcement_alerts SET address = 'private address', street_name = 'private street', description = 'private description' WHERE id = $1`, report); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE parking_spots SET address = 'private address', street_name = 'private street', notes = 'private notes' WHERE id = $1`, spot); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE enforcement_alerts SET street_name = 'other street' WHERE id = $1`, otherReport); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO verifications (user_id, verifiable_type, verifiable_id, verification_type) VALUES ($1, 'enforcement_alert', $2, 'deny')`, userID, otherReport); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE enforcement_alerts SET flagged_count = 1 WHERE id = $1`, otherReport); err != nil {
		t.Fatal(err)
	}
	linkProof := lifecycleCall(t, r, "POST", "/reauth", token, map[string]any{"password": "replacement-password", "mfa_code": mfaCode}, 200)
	lifecycleCall(t, r, "DELETE", "/profile", token, map[string]any{"reauthentication_token": lifecycleString(t, linkProof, "reauthentication_token")}, 428)
	lifecycleCall(t, r, "POST", "/reauth", token, map[string]any{"password": "replacement-password", "purpose": "delete"}, 428)
	proof := lifecycleCall(t, r, "POST", "/reauth", token, map[string]any{"password": "replacement-password", "purpose": "delete", "mfa_code": mfaCode}, 200)
	// A report being inserted concurrently must commit before deletion scrubs
	// authored reports. Its foreign-key check holds a key-share user lock.
	inFlightReportID := uuid.New()
	inFlight, err := db.Beginx()
	if err != nil {
		t.Fatal(err)
	}
	defer inFlight.Rollback()
	if _, err := inFlight.Exec(`INSERT INTO enforcement_alerts (id, reporter_id, location, latitude, longitude, enforcement_type, description, address, street_name) VALUES ($1, $2, ST_SetSRID(ST_MakePoint(-79.38, 43.64), 4326)::geography, 43.64, -79.38, 'ticketing', 'in-flight private description', 'in-flight private address', 'in-flight private street')`, inFlightReportID, userID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM enforcement_alerts WHERE id = $1`, inFlightReportID) })
	body, err := json.Marshal(map[string]any{"reauthentication_token": lifecycleString(t, proof, "reauthentication_token")})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("DELETE", "/profile", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+token)
	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		r.ServeHTTP(response, request)
		deleted <- response
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		var waiting bool
		if err := db.Get(&waiting, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE pid <> pg_backend_pid() AND datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%SELECT id FROM users WHERE id = $1 FOR UPDATE%')`); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case response := <-deleted:
			t.Fatalf("account deletion completed before the concurrent report committed: %d", response.Code)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("account deletion did not wait for the in-flight report")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := inFlight.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case response := <-deleted:
		if response.Code != 204 {
			t.Fatalf("account deletion failed: %d %s", response.Code, response.Body.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("account deletion did not complete after the report committed")
	}
	lifecycleCall(t, r, "GET", "/profile", token, nil, 401)
	var anonymous bool
	if err := db.Get(&anonymous, `SELECT reporter_id IS NULL AND address IS NULL AND street_name IS NULL AND description = '' FROM enforcement_alerts WHERE id=$1`, report); err != nil || !anonymous {
		t.Fatalf("enforcement report not anonymized: %v", err)
	}
	if err := db.Get(&anonymous, `SELECT reporter_id IS NULL AND address IS NULL AND street_name IS NULL AND description = '' FROM enforcement_alerts WHERE id=$1`, inFlightReportID); err != nil || !anonymous {
		t.Fatalf("concurrent enforcement report not anonymized: %v", err)
	}
	if err := db.Get(&anonymous, `SELECT reporter_id IS NULL AND address IS NULL AND street_name IS NULL AND notes IS NULL FROM parking_spots WHERE id=$1`, spot); err != nil || !anonymous {
		t.Fatalf("parking report not anonymized: %v", err)
	}
	var otherStreet string
	if err := db.Get(&otherStreet, `SELECT street_name FROM enforcement_alerts WHERE id = $1`, otherReport); err != nil || otherStreet != "other street" {
		t.Fatalf("another user's report changed: %q %v", otherStreet, err)
	}
	var flags int
	if err := db.Get(&flags, `SELECT flagged_count FROM enforcement_alerts WHERE id = $1`, otherReport); err != nil || flags != 0 {
		t.Fatalf("deleted vote still counted: %d %v", flags, err)
	}
}

func TestSocialAccountDeletionRequiresLinkedIdentityAndMFA(t *testing.T) {
	db := testutil.OpenPostGIS(t)
	gin.SetMode(gin.TestMode)
	cfg := config.Load()
	cfg.JWT.Secret = "account-social-test-secret"
	cfg.JWT.AccessExpiry = 15 * time.Minute
	cfg.OAuth.GoogleServerClientID = "fake-client"
	cfg.OAuth.GoogleClientSecret = "fake-secret"
	id := testutil.User(t, db, 1000)
	var email, username string
	if err := db.QueryRow(`SELECT email, username FROM users WHERE id = $1`, id).Scan(&email, &username); err != nil {
		t.Fatal(err)
	}
	subject := uuid.NewString()
	if _, err := db.Exec(`INSERT INTO oauth_identities (user_id, provider, provider_subject) VALUES ($1, 'google', $2)`, id, subject); err != nil {
		t.Fatal(err)
	}
	secret, err := mfa.GenerateSecret()
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := mfa.EncryptSecret(secret, cfg.JWT.Secret)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE users SET mfa_enabled = true, mfa_secret_encrypted = $2 WHERE id = $1`, id, encrypted); err != nil {
		t.Fatal(err)
	}
	verifier := &fakeIdentityVerifier{identity: &auth.SocialIdentity{Provider: "google", Subject: uuid.NewString(), Email: email}}
	h := NewAuthHandler(db, cfg)
	h.oidc = verifier
	r := gin.New()
	protected := r.Group("/")
	protected.Use(middleware.AuthMiddleware(cfg, db))
	protected.POST("/reauth", h.ReauthenticateForOAuthLink)
	protected.DELETE("/profile", h.DeleteAccount)
	token, err := auth.GenerateAccessToken(id, email, username, false, cfg.JWT.Secret, cfg.JWT.AccessExpiry)
	if err != nil {
		t.Fatal(err)
	}
	mfaCode, err := mfa.Code(secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	credentials := map[string]any{"provider": "google", "authorization_code": "proof", "purpose": "delete", "mfa_code": mfaCode}
	lifecycleCall(t, r, "POST", "/reauth", token, credentials, 403)
	verifier.identity.Subject = subject
	withoutMFA := map[string]any{"provider": "google", "authorization_code": "proof", "purpose": "delete"}
	lifecycleCall(t, r, "POST", "/reauth", token, withoutMFA, 428)
	proof := lifecycleCall(t, r, "POST", "/reauth", token, credentials, 200)
	lifecycleCall(t, r, "DELETE", "/profile", token, map[string]any{"reauthentication_token": lifecycleString(t, proof, "reauthentication_token")}, 204)
}
