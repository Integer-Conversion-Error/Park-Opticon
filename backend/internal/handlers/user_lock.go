package handlers

import (
	"database/sql"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
)

// Lock the account before touching dependent rows. The shared row lock allows
// other writes, while serializing against account deletion and auth-version
// changes. The version must be checked again after a potentially long wait.
func lockUserForDependentWrite(c *gin.Context, tx *sqlx.Tx, userID uuid.UUID) bool {
	var account struct {
		ID          uuid.UUID `db:"id"`
		AuthVersion int64     `db:"auth_version"`
	}
	err := tx.GetContext(c.Request.Context(), &account, `SELECT id, auth_version FROM users WHERE id = $1 AND is_active = true FOR SHARE`, userID)
	if err == sql.ErrNoRows {
		Error(c, http.StatusUnauthorized, "account_inactive", "Invalid or expired token")
		return false
	}
	if err != nil {
		Error(c, http.StatusServiceUnavailable, "auth_unavailable", "Authentication service unavailable")
		return false
	}
	if expected, ok := c.Get("auth_version"); ok {
		if version, valid := expected.(int64); !valid || version != account.AuthVersion {
			Error(c, http.StatusUnauthorized, "session_revoked", "Invalid or expired token")
			return false
		}
	}
	return true
}
