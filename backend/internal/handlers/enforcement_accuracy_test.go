package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func TestEnforcementRejectsMissingOrInaccurateGPS(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("user_id", uuid.New()); c.Next() })
	router.POST("/", NewEnforcementHandler(nil).CreateEnforcementAlert)
	for _, accuracy := range []string{"", `,"accuracy_meters":null`, `,"accuracy_meters":-1`, `,"accuracy_meters":50.01`} {
		body := `{"latitude":43.6,"longitude":-79.4,"enforcement_type":"chalking"` + accuracy + `}`
		res := httptest.NewRecorder()
		router.ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		if res.Code != http.StatusBadRequest {
			t.Errorf("accuracy %q: got status %d, want 400", accuracy, res.Code)
		}
	}
}
