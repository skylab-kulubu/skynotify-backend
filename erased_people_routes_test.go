package main

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/accessgate"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

// A notification writes nothing to a person whose account core is erasing, on
// any channel and whether or not the type is required: the caller reads them
// as disabled, and everyone else gets theirs.
func TestAnErasedPersonGetsNoNotification(t *testing.T) {
	w := newInboxWorld(t)
	ctx := context.Background()
	if err := accessgate.BlockErasure(ctx, w.store.Conn, personAyse.String(), accessgate.SourceCoreEvent, time.Now()); err != nil {
		t.Fatal(err)
	}

	result := w.send("erased-1", reminder("evt-1",
		recipient(personAyse, "ayse@example.com", "email"),
		recipient(personMehmet, "", "email")))
	for name, channel := range result.Channels {
		if channel.Queued != 1 || channel.Failed != 0 || channel.Skipped["disabled"] != 1 || len(channel.Skipped) != 1 {
			t.Errorf("%s %+v", name, channel)
		}
	}
	if len(result.Channels) != 2 {
		t.Fatalf("channels %+v", result.Channels)
	}

	// Required, and to the person alone: still nothing.
	required := w.send("erased-2", map[string]any{
		"type": "team.joined", "recipients": []map[string]any{recipient(personAyse, "")}, "variables": map[string]any{"Team": "WEBLAB"},
	})
	if inbox := required.Channels["inbox"]; inbox.Queued != 0 || inbox.Skipped["disabled"] != 1 {
		t.Errorf("a required type: %+v", inbox)
	}
	if n := w.count(`SELECT (SELECT count(*) FROM mail_queue WHERE recipient_sub = $1 OR recipient_email = 'ayse@example.com')
		+ (SELECT count(*) FROM inbox_items WHERE user_id = $1)`, personAyse); n != 0 {
		t.Errorf("%d rows of the erased person", n)
	}

	// The inbox's own statement refuses them too: a block recorded after the
	// request looked is seen by the write.
	late, err := w.store.InsertNotification(ctx, database.InsertNotificationParams{
		Type: "team.joined", SentBy: "service-account-core", IdempotencyKey: "erased-late", RequestSha256: "x",
	})
	if err != nil {
		t.Fatal(err)
	}
	written, err := w.store.InsertInboxItems(ctx, database.InsertInboxItemsParams{
		NotificationID: late, NotificationType: "team.joined", Title: "Ekibe katıldın", UserIds: []uuid.UUID{personAyse, personMehmet},
	})
	if err != nil || written != 1 {
		t.Errorf("wrote %d items, %v; want Mehmet's alone", written, err)
	}
}
