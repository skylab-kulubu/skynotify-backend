package handlers

import (
	"testing"
	"time"

	"github.com/skylab-kulubu/skynotify-backend/internal/bounce"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/tracking"
)

// The tracked counts are known until the first tracked mail's events begin to
// go, and not from that moment on.
func TestNewsResultsKnowTheTrackedCountsFor90Days(t *testing.T) {
	first := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	row := database.GetNewsResultsRow{Sends: 1, Recipients: 12, Sent: 12, FirstSentAt: first, LastSentAt: first, Tracked: 11, TrackedMails: 12, FirstTrackedAt: first, Openers: 5, Clickers: 0, ClicksKnown: true}
	end := first.Add(tracking.EventRetention)

	before := newsResults(row, bounce.Reader{}, end.Add(-time.Second))
	if before.Tracked == nil || *before.Tracked != 11 || before.Openers == nil || *before.Openers != 5 || before.Clickers == nil || *before.Clickers != 0 ||
		before.TrackingOpenUntil == nil || !before.TrackingOpenUntil.Equal(end) || before.Undelivered != nil || !before.Settled {
		t.Fatalf("a second before: %+v", before)
	}
	at := newsResults(row, bounce.Reader{}, end)
	if at.Tracked != nil || at.Openers != nil || at.Clickers != nil || at.TrackingOpenUntil != nil || at.Sent != 12 {
		t.Fatalf("at 90 days: %+v", at)
	}
	row.TrackingClosed = true
	if closed := newsResults(row, bounce.Reader{}, first); closed.Tracked != nil || closed.Openers != nil || closed.Clickers != nil || closed.TrackingOpenUntil != nil {
		t.Fatalf("tracking closed: %+v", closed)
	}
}
