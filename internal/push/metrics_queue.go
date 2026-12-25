package push

import (
	"context"
	"fmt"
	"time"

	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

// QueueMetrics reports the unexpired backlog, including deliveries leased
// or waiting for a retry, in the mode this process can handle.
type QueueMetrics struct {
	mode Mode
	read func(context.Context, string) (database.ReadPushQueueMetricsRow, error)
}

// NewQueueMetrics leaves an off process with no push queue to poll.
func NewQueueMetrics(db *database.Store, mode Mode) *QueueMetrics {
	if !mode.Writes() || db == nil || db.Queries == nil {
		return nil
	}
	return &QueueMetrics{mode: mode, read: db.ReadPushQueueMetrics}
}

// Prometheus reads both gauges in one bounded query. If it fails, omit the
// two series for this scrape so an outage cannot look like an empty queue.
func (m *QueueMetrics) Prometheus() string {
	if m == nil || m.read == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	r, err := m.read(ctx, string(m.mode))
	if err != nil {
		return ""
	}
	return fmt.Sprintf(`# HELP skynotify_push_pending Unexpired pending push deliveries in the current mode.
# TYPE skynotify_push_pending gauge
skynotify_push_pending %d
# HELP skynotify_push_oldest_pending_age_seconds Age in seconds of the oldest unexpired pending push delivery in this mode, zero if none.
# TYPE skynotify_push_oldest_pending_age_seconds gauge
skynotify_push_oldest_pending_age_seconds %d
`, r.Pending, r.OldestSeconds)
}
