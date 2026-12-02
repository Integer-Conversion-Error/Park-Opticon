package worker

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/solace-esadnkaya/parkopticon-backend/internal/config"
	"github.com/solace-esadnkaya/parkopticon-backend/internal/notifications"
	"github.com/solace-esadnkaya/parkopticon-backend/internal/testutil"
)

type reassigningSender struct {
	messages  []notifications.Message
	onSend    func()
	permanent bool
}

func (s *reassigningSender) SendBatch(_ context.Context, messages []notifications.Message) ([]notifications.SendResult, error) {
	s.messages = append(s.messages, messages...)
	if s.onSend != nil {
		s.onSend()
	}
	results := make([]notifications.SendResult, len(messages))
	for i := range results {
		if s.permanent {
			results[i] = notifications.SendResult{Err: fmt.Errorf("invalid device"), Permanent: true}
		} else {
			results[i].TicketID = "accepted"
		}
	}
	return results, nil
}

func seedPrivateDelivery(t *testing.T, db *sqlx.DB, owner, deviceID uuid.UUID) (uuid.UUID, uuid.UUID) {
	t.Helper()
	var notificationID, deliveryID uuid.UUID
	if err := db.Get(&notificationID, `INSERT INTO notifications (user_id, title, body, notification_type, related_type, related_id) VALUES ($1, 'Private enforcement alert', 'Your parked car is 42 metres away', 'enforcement_alert', 'enforcement_alert', $2) RETURNING id`, owner, uuid.New()); err != nil {
		t.Fatal(err)
	}
	if err := db.Get(&deliveryID, `INSERT INTO notification_deliveries (notification_id, device_id) VALUES ($1, $2) RETURNING id`, notificationID, deviceID); err != nil {
		t.Fatal(err)
	}
	return notificationID, deliveryID
}

func privacyDispatcher(db *sqlx.DB) *AlertDispatcher {
	return NewAlertDispatcher(db, &config.Config{Worker: config.WorkerConfig{
		AlertDispatchInterval: time.Second,
		JobLeaseDuration:      time.Minute,
		DispatchBatchSize:     10,
		DeliveryBatchSize:     10,
	}})
}

func TestPushPrivacyDoesNotDeliverFormerOwnerQueue(t *testing.T) {
	db := testutil.OpenPostGIS(t)
	ownerA := testutil.User(t, db, 1000)
	ownerB := testutil.User(t, db, 1000)
	var deviceID uuid.UUID
	if err := db.Get(&deviceID, `INSERT INTO user_devices (user_id, push_token) VALUES ($1, $2) RETURNING id`, ownerA, "ExpoPushToken[privacy-"+uuid.NewString()+"]"); err != nil {
		t.Fatal(err)
	}
	oldNotificationID, oldDeliveryID := seedPrivateDelivery(t, db, ownerA, deviceID)
	if _, err := db.Exec(`UPDATE user_devices SET user_id = $2, updated_at = clock_timestamp() WHERE id = $1`, deviceID, ownerB); err != nil {
		t.Fatal(err)
	}
	dispatcher := privacyDispatcher(db)
	if claimed, err := dispatcher.claimDeliveryBatch(context.Background()); err != nil || len(claimed) != 0 {
		t.Fatalf("former owner's delivery was claimable: %#v, %v", claimed, err)
	}
	_, currentDeliveryID := seedPrivateDelivery(t, db, ownerB, deviceID)
	sender := &reassigningSender{}
	dispatcher.push = sender
	if err := dispatcher.processDeliveryBatch(context.Background()); err != nil {
		t.Fatal(err)
	}
	var oldStatus, reason, currentStatus, inAppBody string
	if err := db.QueryRow(`SELECT status, error_message FROM notification_deliveries WHERE id = $1`, oldDeliveryID).Scan(&oldStatus, &reason); err != nil {
		t.Fatal(err)
	}
	if oldStatus != "failed" || reason != "push device owner changed" {
		t.Fatalf("former owner's delivery was not cancelled: %q %q", oldStatus, reason)
	}
	if err := db.Get(&currentStatus, `SELECT status FROM notification_deliveries WHERE id = $1`, currentDeliveryID); err != nil || currentStatus != "sent" {
		t.Fatalf("current owner's delivery did not send: %q %v", currentStatus, err)
	}
	if len(sender.messages) != 1 {
		t.Fatalf("sent %d messages, want only current owner's message", len(sender.messages))
	}
	assertPrivatePushPayload(t, sender.messages[0])
	if err := db.Get(&inAppBody, `SELECT body FROM notifications WHERE id = $1 AND user_id = $2`, oldNotificationID, ownerA); err != nil || inAppBody != "Your parked car is 42 metres away" {
		t.Fatalf("in-app notification details changed: %q %v", inAppBody, err)
	}
}

func TestPushPrivacyInFlightReassignmentCannotDisableNewOwner(t *testing.T) {
	for _, tc := range []struct {
		name      string
		newOwner  bool
		permanent bool
	}{
		{"changed owner, permanent provider failure", true, true},
		{"same owner, re-registered device", false, true},
		{"changed owner, accepted by provider", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := testutil.OpenPostGIS(t)
			ownerA := testutil.User(t, db, 1000)
			ownerB := testutil.User(t, db, 1000)
			var deviceID uuid.UUID
			if err := db.Get(&deviceID, `INSERT INTO user_devices (user_id, push_token) VALUES ($1, $2) RETURNING id`, ownerA, "ExpoPushToken[privacy-"+uuid.NewString()+"]"); err != nil {
				t.Fatal(err)
			}
			_, deliveryID := seedPrivateDelivery(t, db, ownerA, deviceID)
			newOwner := ownerA
			if tc.newOwner {
				newOwner = ownerB
			}
			sender := &reassigningSender{permanent: tc.permanent, onSend: func() {
				if _, err := db.Exec(`UPDATE user_devices SET user_id = $2, updated_at = clock_timestamp() WHERE id = $1`, deviceID, newOwner); err != nil {
					t.Fatal(err)
				}
			}}
			dispatcher := privacyDispatcher(db)
			dispatcher.push = sender
			if err := dispatcher.processDeliveryBatch(context.Background()); err != nil {
				t.Fatal(err)
			}
			if len(sender.messages) != 1 {
				t.Fatalf("got %d messages, want 1", len(sender.messages))
			}
			assertPrivatePushPayload(t, sender.messages[0])
			var active bool
			var actualOwner uuid.UUID
			if err := db.QueryRow(`SELECT user_id, is_active FROM user_devices WHERE id = $1`, deviceID).Scan(&actualOwner, &active); err != nil || !active || actualOwner != newOwner {
				t.Fatalf("current registration changed by stale result: owner=%s active=%v err=%v", actualOwner, active, err)
			}
			var status string
			if err := db.Get(&status, `SELECT status FROM notification_deliveries WHERE id = $1`, deliveryID); err != nil {
				t.Fatal(err)
			}
			if tc.permanent && status != "failed" || !tc.permanent && status != "sent" {
				t.Fatalf("unexpected delivery status %q", status)
			}
		})
	}
}
