package worker

import (
	"testing"
	"time"

	"github.com/solace-esadnkaya/parkopticon-backend/internal/config"
	"github.com/solace-esadnkaya/parkopticon-backend/internal/testutil"
)

func TestExpiryCheckerExpiresReportsAndScrubsOldPrivateData(t *testing.T) {
	db := testutil.OpenPostGIS(t)
	user := testutil.User(t, db, 1000)
	expiredSpot := testutil.Report(t, db, "parking", user, 43.642567, -79.387054, 0)
	expiredAlert := testutil.Report(t, db, "enforcement", user, 43.642567, -79.387054, 0)
	activeSpot := testutil.Report(t, db, "parking", user, 43.642567, -79.387054, 100)
	oldAlert := testutil.Report(t, db, "enforcement", user, 43.642567, -79.387054, 100)
	oldSpot := testutil.Report(t, db, "parking", user, 43.642567, -79.387054, 200)
	streetOnlyAlert := testutil.Report(t, db, "enforcement", user, 43.642567, -79.387054, 200)
	streetOnlySpot := testutil.Report(t, db, "parking", user, 43.642567, -79.387054, 300)

	if _, err := db.Exec(`UPDATE parking_spots SET expires_at = CURRENT_TIMESTAMP - INTERVAL '1 minute' WHERE id = $1`, expiredSpot); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE enforcement_alerts SET expires_at = CURRENT_TIMESTAMP - INTERVAL '1 minute' WHERE id = $1`, expiredAlert); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE enforcement_alerts SET expires_at = CURRENT_TIMESTAMP - INTERVAL '91 days', address = 'private address', street_name = 'private street' WHERE id = $1`, oldAlert); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE parking_spots SET expires_at = CURRENT_TIMESTAMP - INTERVAL '91 days', address = 'private address', street_name = 'private street', notes = 'private notes' WHERE id = $1`, oldSpot); err != nil {
		t.Fatal(err)
	}
	// Rows already anonymized by older worker versions can still have a street name.
	if _, err := db.Exec(`UPDATE enforcement_alerts SET expires_at = CURRENT_TIMESTAMP - INTERVAL '91 days', reporter_id = NULL, description = '', address = NULL, street_name = 'private street' WHERE id = $1`, streetOnlyAlert); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE parking_spots SET expires_at = CURRENT_TIMESTAMP - INTERVAL '91 days', reporter_id = NULL, address = NULL, notes = NULL, street_name = 'private street' WHERE id = $1`, streetOnlySpot); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE parking_spots SET street_name = 'active spot street' WHERE id = $1`, activeSpot); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE enforcement_alerts SET street_name = 'recent alert street' WHERE id = $1`, expiredAlert); err != nil {
		t.Fatal(err)
	}

	checker := NewExpiryChecker(db, &config.Config{Worker: config.WorkerConfig{ExpiryCheckInterval: time.Minute}})
	checker.run()
	for _, fixture := range []struct{ table, id, want string }{
		{"parking_spots", expiredSpot.String(), "expired"},
		{"enforcement_alerts", expiredAlert.String(), "expired"},
		{"parking_spots", activeSpot.String(), "available"},
		{"enforcement_alerts", oldAlert.String(), "expired"},
		{"parking_spots", oldSpot.String(), "expired"},
	} {
		var status string
		if err := db.Get(&status, `SELECT status FROM `+fixture.table+` WHERE id = $1`, fixture.id); err != nil {
			t.Fatal(err)
		}
		if status != fixture.want {
			t.Errorf("%s %s: status %s, want %s", fixture.table, fixture.id, status, fixture.want)
		}
	}
	for _, fixture := range []struct{ table, id string }{
		{"parking_spots", oldSpot.String()}, {"parking_spots", streetOnlySpot.String()},
		{"enforcement_alerts", oldAlert.String()}, {"enforcement_alerts", streetOnlyAlert.String()},
	} {
		var scrubbed bool
		if err := db.Get(&scrubbed, `SELECT reporter_id IS NULL AND address IS NULL AND street_name IS NULL FROM `+fixture.table+` WHERE id = $1`, fixture.id); err != nil || !scrubbed {
			t.Fatalf("%s %s retained private data: %v", fixture.table, fixture.id, err)
		}
	}
	for _, fixture := range []struct{ table, id, want string }{
		{"parking_spots", activeSpot.String(), "active spot street"},
		{"enforcement_alerts", expiredAlert.String(), "recent alert street"},
	} {
		var street string
		if err := db.Get(&street, `SELECT street_name FROM `+fixture.table+` WHERE id = $1`, fixture.id); err != nil || street != fixture.want {
			t.Fatalf("%s %s unexpectedly changed street: %q %v", fixture.table, fixture.id, street, err)
		}
	}
}
