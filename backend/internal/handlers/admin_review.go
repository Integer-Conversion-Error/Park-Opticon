package handlers

import (
	"database/sql"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// GetDashboardStats counts the full tables instead of a paginated list.
func (h *AdminHandler) GetDashboardStats(c *gin.Context) {
	var stats struct {
		TotalUsers        int64 `db:"total_users" json:"total_users"`
		TotalParkingSpots int64 `db:"total_parking_spots" json:"total_parking_spots"`
		ActiveAlerts      int64 `db:"active_alerts" json:"active_alerts"`
		TotalReports      int64 `db:"total_reports" json:"total_reports"`
	}
	err := h.db.GetContext(c.Request.Context(), &stats, `
		SELECT (SELECT COUNT(*) FROM users) AS total_users,
		       (SELECT COUNT(*) FROM parking_spots) AS total_parking_spots,
		       (SELECT COUNT(*) FROM enforcement_alerts WHERE status = 'active' AND expires_at > CURRENT_TIMESTAMP) AS active_alerts,
		       (SELECT COUNT(*) FROM parking_spots) + (SELECT COUNT(*) FROM enforcement_alerts) AS total_reports
	`)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load dashboard"})
		return
	}
	c.JSON(http.StatusOK, stats)
}

type flaggedReport struct {
	ID            uuid.UUID `db:"id" json:"id"`
	Kind          string    `db:"kind" json:"kind"`
	Description   string    `db:"description" json:"description"`
	Latitude      float64   `db:"latitude" json:"latitude"`
	Longitude     float64   `db:"longitude" json:"longitude"`
	FlaggedCount  int       `db:"flagged_count" json:"flagged_count"`
	VerifiedCount int       `db:"verified_by_count" json:"verified_by_count"`
	CreatedAt     time.Time `db:"created_at" json:"created_at"`
}

// GetFlaggedReports shows currently visible reports with at least one denial.
func (h *AdminHandler) GetFlaggedReports(c *gin.Context) {
	limit, offset, ok := parsePagination(c, 50, 200)
	if !ok {
		return
	}
	reports := []flaggedReport{}
	err := h.db.SelectContext(c.Request.Context(), &reports, `
		SELECT id, kind, description, latitude, longitude, flagged_count, verified_by_count, created_at
		FROM (
		 SELECT id, 'enforcement' AS kind, enforcement_type AS description, latitude, longitude,
		        flagged_count, verified_by_count, created_at
		 FROM enforcement_alerts
		 WHERE status = 'active' AND expires_at > CURRENT_TIMESTAMP AND flagged_count > 0
		 UNION ALL
		 SELECT id, 'parking' AS kind, COALESCE(NULLIF(address, ''), 'Open parking') AS description,
		        latitude, longitude, flagged_count, verified_by_count, created_at
		 FROM parking_spots
		 WHERE status = 'available' AND (expires_at IS NULL OR expires_at > CURRENT_TIMESTAMP) AND flagged_count > 0
		) reports ORDER BY flagged_count DESC, created_at DESC, id LIMIT $1 OFFSET $2
	`, limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load flagged reports"})
		return
	}
	c.JSON(http.StatusOK, reports)
}

// ResolveFlaggedReport removes a flagged report and writes its audit record in
// the same transaction. Audit failure must not silently permit moderation.
func (h *AdminHandler) ResolveFlaggedReport(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid report ID"})
		return
	}
	kind := c.Param("kind")
	var query string
	switch kind {
	case "enforcement":
		query = `UPDATE enforcement_alerts SET status = 'resolved', resolved_at = CURRENT_TIMESTAMP
			WHERE id = $1 AND status = 'active' AND expires_at > CURRENT_TIMESTAMP AND flagged_count > 0`
	case "parking":
		query = `UPDATE parking_spots SET status = 'expired', expires_at = LEAST(COALESCE(expires_at, CURRENT_TIMESTAMP), CURRENT_TIMESTAMP)
			WHERE id = $1 AND status = 'available' AND (expires_at IS NULL OR expires_at > CURRENT_TIMESTAMP) AND flagged_count > 0`
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid report type"})
		return
	}
	actor, ok := c.Get("user_id")
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Authentication required"})
		return
	}
	tx, err := h.db.BeginTxx(c.Request.Context(), &sql.TxOptions{})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to resolve report"})
		return
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(c.Request.Context(), query, id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to resolve report"})
		return
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		c.JSON(http.StatusNotFound, gin.H{"error": "Flagged report not found or already resolved"})
		return
	}
	_, err = tx.ExecContext(c.Request.Context(), `
		INSERT INTO audit_logs (user_id, action, entity_type, entity_id, ip_address, user_agent)
		VALUES ($1, 'moderation.resolve', $2, $3, $4, $5)
	`, actor, kind, id, c.ClientIP(), c.Request.UserAgent())
	if err != nil || tx.Commit() != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to resolve report"})
		return
	}
	c.Status(http.StatusNoContent)
}
