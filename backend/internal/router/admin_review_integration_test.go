package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/solace-esadnkaya/parkopticon-backend/internal/auth"
	"github.com/solace-esadnkaya/parkopticon-backend/internal/config"
	"github.com/solace-esadnkaya/parkopticon-backend/internal/testutil"
)

func TestAdminReviewIntegration(t *testing.T) {
	db := testutil.OpenPostGIS(t)
	gin.SetMode(gin.TestMode)
	cfg := config.Load()
	cfg.Server.Env = "test"
	cfg.JWT.Secret = "admin-review-test-secret"
	cfg.Security.DefaultRequestsPerMinute = 1000
	cfg.Security.AdminRequestsPerMinute = 1000
	router := Setup(db, cfg)
	admin := testutil.User(t, db, 1000)
	driver := testutil.User(t, db, 1000)
	if _, err := db.Exec(`UPDATE users SET is_admin = true, mfa_enabled = true WHERE id = $1`, admin); err != nil {
		t.Fatal(err)
	}
	adminToken, err := auth.GenerateAdminVerifiedAccessToken(admin, "admin@example.invalid", "admin", true, cfg.JWT.Secret, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	noMFAToken, err := auth.GenerateAccessToken(admin, "admin@example.invalid", "admin", true, cfg.JWT.Secret, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	driverToken, err := auth.GenerateAccessToken(driver, "driver@example.invalid", "driver", false, cfg.JWT.Secret, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path, token string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		if response.Code != want {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, response.Code, want, response.Body.String())
		}
		return response
	}
	call("GET", "/api/v1/admin/dashboard", "", http.StatusUnauthorized)
	call("GET", "/api/v1/admin/dashboard", driverToken, http.StatusForbidden)
	call("GET", "/api/v1/admin/dashboard", noMFAToken, http.StatusPreconditionRequired)

	var before struct {
		TotalParkingSpots int `json:"total_parking_spots"`
		TotalReports      int `json:"total_reports"`
	}
	if err := json.Unmarshal(call("GET", "/api/v1/admin/dashboard", adminToken, http.StatusOK).Body.Bytes(), &before); err != nil {
		t.Fatal(err)
	}
	batch := uuid.NewString()
	_, err = db.Exec(`INSERT INTO parking_spots (reporter_id, location, latitude, longitude, notes)
		SELECT $1, ST_SetSRID(ST_MakePoint(-79.38, 43.65),4326)::geography, 43.65, -79.38, $2 FROM generate_series(1, 101)`, admin, batch)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec(`DELETE FROM parking_spots WHERE notes = $1`, batch); err != nil {
			t.Error(err)
		}
	})
	var after struct {
		TotalParkingSpots int `json:"total_parking_spots"`
		TotalReports      int `json:"total_reports"`
	}
	if err := json.Unmarshal(call("GET", "/api/v1/admin/dashboard", adminToken, http.StatusOK).Body.Bytes(), &after); err != nil {
		t.Fatal(err)
	}
	if after.TotalParkingSpots-before.TotalParkingSpots != 101 || after.TotalReports-before.TotalReports != 101 {
		t.Fatalf("dashboard must count beyond first page: before=%+v after=%+v", before, after)
	}

	enforcement := testutil.Report(t, db, "enforcement", driver, 43.65, -79.38, 0)
	parking := testutil.Report(t, db, "parking", driver, 43.65, -79.38, 0)
	if _, err := db.Exec(`UPDATE enforcement_alerts SET flagged_count = 3 WHERE id = $1`, enforcement); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE parking_spots SET flagged_count = 1 WHERE id = $1`, parking); err != nil {
		t.Fatal(err)
	}
	call("GET", "/api/v1/admin/flagged-reports", driverToken, http.StatusForbidden)
	call("GET", "/api/v1/admin/flagged-reports", noMFAToken, http.StatusPreconditionRequired)
	var reports []struct {
		ID   uuid.UUID `json:"id"`
		Kind string    `json:"kind"`
	}
	if err := json.Unmarshal(call("GET", "/api/v1/admin/flagged-reports?limit=200", adminToken, http.StatusOK).Body.Bytes(), &reports); err != nil {
		t.Fatal(err)
	}
	found := map[uuid.UUID]string{}
	for _, report := range reports {
		found[report.ID] = report.Kind
	}
	if found[enforcement] != "enforcement" || found[parking] != "parking" {
		t.Fatalf("missing flagged reports: %#v", reports)
	}
	path := fmt.Sprintf("/api/v1/admin/flagged-reports/enforcement/%s/resolve", enforcement)
	call("POST", path, driverToken, http.StatusForbidden)
	call("POST", path, noMFAToken, http.StatusPreconditionRequired)
	call("POST", path, adminToken, http.StatusNoContent)
	call("POST", path, adminToken, http.StatusNotFound)
	call("POST", fmt.Sprintf("/api/v1/admin/flagged-reports/parking/%s/resolve", parking), adminToken, http.StatusNoContent)
	call("POST", fmt.Sprintf("/api/v1/admin/flagged-reports/invalid/%s/resolve", parking), adminToken, http.StatusBadRequest)
	for _, entry := range []struct {
		id            uuid.UUID
		table, status string
	}{{enforcement, "enforcement_alerts", "resolved"}, {parking, "parking_spots", "expired"}} {
		var status string
		if err := db.Get(&status, `SELECT status FROM `+entry.table+` WHERE id = $1`, entry.id); err != nil || status != entry.status {
			t.Fatalf("%s status %q: %v", entry.table, status, err)
		}
		var count int
		if err := db.Get(&count, `SELECT COUNT(*) FROM audit_logs WHERE user_id = $1 AND action = 'moderation.resolve' AND entity_id = $2`, admin, entry.id); err != nil || count != 1 {
			t.Fatalf("audit count %d: %v", count, err)
		}
	}
}
