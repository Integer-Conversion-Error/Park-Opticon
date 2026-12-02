package handlers

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/solace-esadnkaya/parkopticon-backend/internal/auth"
)

type resetEmailSender interface {
	configured() bool
	send(context.Context, string, string) error
}

type resendEmailSender struct{ apiKey, from string }

func (s *resendEmailSender) configured() bool {
	return strings.TrimSpace(s.apiKey) != "" && strings.TrimSpace(s.from) != ""
}
func (s *resendEmailSender) send(ctx context.Context, address, code string) error {
	body, err := json.Marshal(map[string]any{"from": s.from, "to": []string{address}, "subject": "Reset your Park Opticon password", "text": "Enter this code in Park Opticon to reset your password. It expires in 15 minutes and can be used once.\n\n" + code + "\n\nIf you didn't request this, you can ignore this email."})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.resend.com/emails", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.apiKey)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 8 * time.Second}
	response, err := client.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("email provider returned status %d", response.StatusCode)
	}
	return nil
}

// RequestPasswordReset gives the same response for unknown and passwordless accounts.
func (h *AuthHandler) RequestPasswordReset(c *gin.Context) {
	started := time.Now()
	// Keep request latency independent of provider/network time and pad the
	// short database path for both known and unknown accounts.
	var req struct {
		Email string `json:"email" binding:"required,email,max=255"`
	}
	if c.ShouldBindJSON(&req) != nil {
		BadRequest(c, "invalid_email", "Enter a valid email address")
		return
	}
	if h.emailSender == nil || !h.emailSender.configured() {
		Error(c, http.StatusServiceUnavailable, "recovery_unavailable", "Password recovery is unavailable. Try again later.")
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	var userID uuid.UUID
	err := h.db.GetContext(c.Request.Context(), &userID, `SELECT id FROM users WHERE email = $1 AND is_active = true AND password_hash IS NOT NULL`, email)
	if err == nil {
		code, codeErr := newOAuthNonce()
		if codeErr == nil {
			tx, txErr := h.db.BeginTxx(c.Request.Context(), nil)
			if txErr == nil {
				defer tx.Rollback()
				// Match deletion's user-before-child lock order, including when
				// a previous reset token already exists.
				var lockedUser uuid.UUID
				txErr = tx.GetContext(c.Request.Context(), &lockedUser, `SELECT id FROM users WHERE id = $1 AND is_active = true AND password_hash IS NOT NULL FOR UPDATE`, userID)
				if txErr == nil {
					_, txErr = tx.ExecContext(c.Request.Context(), `UPDATE account_tokens SET used_at = CURRENT_TIMESTAMP WHERE user_id = $1 AND token_type = 'password_reset' AND used_at IS NULL`, userID)
				}
				if txErr == nil {
					_, txErr = tx.ExecContext(c.Request.Context(), `INSERT INTO account_tokens (user_id, token_type, token_hash, expires_at) VALUES ($1, 'password_reset', $2, CURRENT_TIMESTAMP + INTERVAL '15 minutes')`, userID, auth.HashToken(code))
				}
				if txErr == nil {
					txErr = tx.Commit()
				}
				if txErr == nil {
					go func() {
						ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
						defer cancel()
						if sendErr := h.emailSender.send(ctx, email, code); sendErr != nil {
							log.Print("password reset delivery failed")
						}
					}()
				} else {
					log.Print("password reset storage failed")
				}
			} else {
				log.Print("password reset storage failed")
			}
		} else {
			log.Print("password reset token generation failed")
		}
	} else if err != sql.ErrNoRows {
		log.Print("password reset account lookup failed")
	}
	if remaining := 350*time.Millisecond - time.Since(started); remaining > 0 {
		time.Sleep(remaining)
	}
	c.JSON(http.StatusAccepted, gin.H{"message": "If an eligible account exists, a reset code will be sent."})
}

func (h *AuthHandler) ConfirmPasswordReset(c *gin.Context) {
	var req struct {
		Code     string `json:"code" binding:"required,min=32,max=128"`
		Password string `json:"password" binding:"required,min=8,max=72"`
		MFACode  string `json:"mfa_code"`
	}
	if c.ShouldBindJSON(&req) != nil {
		BadRequest(c, "invalid_reset_request", "Enter a valid reset code and a password of at least 8 characters")
		return
	}
	hashed, err := auth.HashPassword(req.Password)
	if err != nil {
		Error(c, http.StatusInternalServerError, "reset_failed", "Unable to reset your password")
		return
	}
	tx, err := h.db.BeginTxx(c.Request.Context(), nil)
	if err != nil {
		Error(c, http.StatusInternalServerError, "reset_failed", "Unable to reset your password")
		return
	}
	defer tx.Rollback()
	var userID uuid.UUID
	codeHash := auth.HashToken(strings.TrimSpace(req.Code))
	err = tx.GetContext(c.Request.Context(), &userID, `SELECT user_id FROM account_tokens WHERE token_hash = $1 AND token_type = 'password_reset' AND used_at IS NULL AND expires_at > CURRENT_TIMESTAMP`, codeHash)
	if err == sql.ErrNoRows {
		Error(c, http.StatusBadRequest, "reset_invalid", "This reset code is invalid or expired")
		return
	}
	if err != nil {
		Error(c, http.StatusInternalServerError, "reset_failed", "Unable to reset your password")
		return
	}
	// Lock the account before the token to match account deletion, and
	// revalidate the token after waiting for either row.
	var lockedUser uuid.UUID
	err = tx.GetContext(c.Request.Context(), &lockedUser, `SELECT id FROM users WHERE id = $1 AND is_active = true AND password_hash IS NOT NULL FOR UPDATE`, userID)
	if err == sql.ErrNoRows {
		Error(c, http.StatusBadRequest, "reset_invalid", "This reset code is invalid or expired")
		return
	}
	if err != nil {
		Error(c, http.StatusInternalServerError, "reset_failed", "Unable to reset your password")
		return
	}
	var lockedToken uuid.UUID
	err = tx.GetContext(c.Request.Context(), &lockedToken, `SELECT id FROM account_tokens WHERE user_id = $1 AND token_hash = $2 AND token_type = 'password_reset' AND used_at IS NULL AND expires_at > CURRENT_TIMESTAMP FOR UPDATE`, userID, codeHash)
	if err == sql.ErrNoRows {
		Error(c, http.StatusBadRequest, "reset_invalid", "This reset code is invalid or expired")
		return
	}
	if err != nil {
		Error(c, http.StatusInternalServerError, "reset_failed", "Unable to reset your password")
		return
	}
	if !h.verifyOAuthLinkMFA(c, tx, userID, req.MFACode) {
		return
	}
	if _, err = tx.ExecContext(c.Request.Context(), `UPDATE users SET password_hash = $2, updated_at = CURRENT_TIMESTAMP WHERE id = $1`, userID, hashed); err == nil {
		_, err = tx.ExecContext(c.Request.Context(), `UPDATE account_tokens SET used_at = CURRENT_TIMESTAMP WHERE user_id = $1 AND token_type = 'password_reset' AND used_at IS NULL`, userID)
	}
	if err == nil {
		err = revokeAllSessions(c, tx, userID)
	}
	if err != nil || tx.Commit() != nil {
		Error(c, http.StatusInternalServerError, "reset_failed", "Unable to reset your password")
		return
	}
	c.Status(http.StatusNoContent)
}

func revokeAllSessions(c *gin.Context, tx *sqlx.Tx, userID uuid.UUID) error {
	if _, err := tx.ExecContext(c.Request.Context(), `UPDATE users SET auth_version = auth_version + 1, push_notification_token = NULL WHERE id = $1`, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(c.Request.Context(), `UPDATE user_sessions SET revoked_at = CURRENT_TIMESTAMP WHERE user_id = $1 AND revoked_at IS NULL`, userID); err != nil {
		return err
	}
	_, err := tx.ExecContext(c.Request.Context(), `UPDATE user_devices SET is_active = false, updated_at = CURRENT_TIMESTAMP WHERE user_id = $1 AND is_active = true`, userID)
	return err
}

func (h *AuthHandler) LogoutAll(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	tx, err := h.db.BeginTxx(c.Request.Context(), nil)
	if err != nil {
		Error(c, http.StatusInternalServerError, "logout_failed", "Unable to sign out everywhere")
		return
	}
	defer tx.Rollback()
	if err = revokeAllSessions(c, tx, userID); err != nil {
		Error(c, http.StatusInternalServerError, "logout_failed", "Unable to sign out everywhere")
		return
	}
	if err = tx.Commit(); err != nil {
		Error(c, http.StatusInternalServerError, "logout_failed", "Unable to sign out everywhere")
		return
	}
	c.Status(http.StatusNoContent)
}

func (h *AuthHandler) DeleteAccount(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	var req struct {
		ReauthToken string `json:"reauthentication_token" binding:"required"`
	}
	if c.ShouldBindJSON(&req) != nil {
		BadRequest(c, "reauthentication_required", "Confirm your account before deleting it")
		return
	}
	tx, err := h.db.BeginTxx(c.Request.Context(), nil)
	if err != nil {
		Error(c, http.StatusInternalServerError, "deletion_failed", "Unable to delete your account")
		return
	}
	defer tx.Rollback()
	// Serialize deletion with writes referencing this account. A report that
	// starts before this lock must finish before the scrub; one that starts
	// after it cannot be inserted once the user has been deleted.
	var lockedUser uuid.UUID
	if err = tx.GetContext(c.Request.Context(), &lockedUser, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, userID); err != nil {
		if err == sql.ErrNoRows {
			Error(c, http.StatusUnauthorized, "account_inactive", "Invalid or expired token")
			return
		}
		Error(c, http.StatusInternalServerError, "deletion_failed", "Unable to delete your account")
		return
	}
	// The request may have waited for a concurrent logout or password reset
	// after middleware authenticated it. Do not use a stale session's proof.
	if expected, ok := c.Get("auth_version"); ok {
		var currentVersion int64
		if err = tx.GetContext(c.Request.Context(), &currentVersion, `SELECT auth_version FROM users WHERE id = $1`, userID); err != nil {
			Error(c, http.StatusInternalServerError, "deletion_failed", "Unable to delete your account")
			return
		}
		if version, valid := expected.(int64); !valid || version != currentVersion {
			Error(c, http.StatusUnauthorized, "session_revoked", "Invalid or expired token")
			return
		}
	}
	var proof uuid.UUID
	err = tx.GetContext(c.Request.Context(), &proof, `UPDATE oauth_link_reauth_tokens SET used_at = CURRENT_TIMESTAMP WHERE user_id = $1 AND token_hash = $2 AND purpose = 'delete' AND used_at IS NULL AND expires_at > CURRENT_TIMESTAMP RETURNING id`, userID, auth.HashToken(req.ReauthToken))
	if err == sql.ErrNoRows {
		Error(c, http.StatusPreconditionRequired, "reauthentication_required", "Confirm your account again before deleting it")
		return
	}
	if err != nil {
		Error(c, http.StatusInternalServerError, "deletion_failed", "Unable to delete your account")
		return
	}
	// Preserve useful reports without free-form data that could identify their author.
	if _, err = tx.ExecContext(c.Request.Context(), `UPDATE parking_spots SET reporter_id = NULL, address = NULL, street_name = NULL, notes = NULL WHERE reporter_id = $1`, userID); err == nil {
		_, err = tx.ExecContext(c.Request.Context(), `UPDATE enforcement_alerts SET reporter_id = NULL, address = NULL, street_name = NULL, description = '' WHERE reporter_id = $1`, userID)
	}
	if err == nil {
		_, err = tx.ExecContext(c.Request.Context(), `DELETE FROM parking_spot_photos WHERE uploader_id = $1`, userID)
	}
	if err == nil {
		_, err = tx.ExecContext(c.Request.Context(), `DELETE FROM enforcement_alert_photos WHERE uploader_id = $1`, userID)
	}
	if err == nil {
		_, err = tx.ExecContext(c.Request.Context(), `UPDATE audit_logs SET user_id = NULL, ip_address = NULL, user_agent = NULL, request_data = NULL, entity_id = CASE WHEN entity_id = $1 THEN NULL ELSE entity_id END WHERE user_id = $1`, userID)
	}
	if err == nil {
		// Verifications cascade with the account; update the cached counts first
		// so anonymous community reports no longer count the deleted votes.
		_, err = tx.ExecContext(c.Request.Context(), `UPDATE parking_spots p SET verified_by_count = (SELECT COUNT(*) FROM verifications v WHERE v.verifiable_type = 'parking_spot' AND v.verifiable_id = p.id AND v.user_id <> $1 AND v.verification_type = 'confirm'), flagged_count = (SELECT COUNT(*) FROM verifications v WHERE v.verifiable_type = 'parking_spot' AND v.verifiable_id = p.id AND v.user_id <> $1 AND v.verification_type = 'deny') WHERE EXISTS (SELECT 1 FROM verifications v WHERE v.verifiable_type = 'parking_spot' AND v.verifiable_id = p.id AND v.user_id = $1)`, userID)
	}
	if err == nil {
		_, err = tx.ExecContext(c.Request.Context(), `UPDATE enforcement_alerts e SET verified_by_count = (SELECT COUNT(*) FROM verifications v WHERE v.verifiable_type = 'enforcement_alert' AND v.verifiable_id = e.id AND v.user_id <> $1 AND v.verification_type = 'confirm'), flagged_count = (SELECT COUNT(*) FROM verifications v WHERE v.verifiable_type = 'enforcement_alert' AND v.verifiable_id = e.id AND v.user_id <> $1 AND v.verification_type = 'deny') WHERE EXISTS (SELECT 1 FROM verifications v WHERE v.verifiable_type = 'enforcement_alert' AND v.verifiable_id = e.id AND v.user_id = $1)`, userID)
	}
	if err == nil {
		_, err = tx.ExecContext(c.Request.Context(), `DELETE FROM users WHERE id = $1`, userID)
	}
	if err != nil || tx.Commit() != nil {
		Error(c, http.StatusInternalServerError, "deletion_failed", "Unable to delete your account")
		return
	}
	c.Status(http.StatusNoContent)
}
