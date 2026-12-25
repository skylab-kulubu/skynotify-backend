package push

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

func TestPushQueueMetrics(t *testing.T) {
	for _, mode := range []Mode{"", Off, "unknown"} {
		if got := NewQueueMetrics(database.NewStore(nil), mode).Prometheus(); got != "" {
			t.Errorf("mode %q published queue metrics", mode)
		}
	}
	if got := NewQueueMetrics(nil, On).Prometheus(); got != "" {
		t.Fatal("a missing store published queue metrics")
	}
	const want = "# HELP skynotify_push_pending Unexpired pending push deliveries in the current mode.\n" +
		"# TYPE skynotify_push_pending gauge\n" +
		"skynotify_push_pending 3\n" +
		"# HELP skynotify_push_oldest_pending_age_seconds Age in seconds of the oldest unexpired pending push delivery in this mode, zero if none.\n" +
		"# TYPE skynotify_push_oldest_pending_age_seconds gauge\n" +
		"skynotify_push_oldest_pending_age_seconds 42\n"
	calls := 0
	m := &QueueMetrics{mode: Validate, read: func(ctx context.Context, mode string) (database.ReadPushQueueMetricsRow, error) {
		calls++
		if until, ok := ctx.Deadline(); !ok || time.Until(until) > time.Second || mode != "validate" {
			t.Fatal("expected one bounded read of the configured mode")
		}
		if calls == 2 {
			return database.ReadPushQueueMetricsRow{}, errors.New("private database error")
		}
		return database.ReadPushQueueMetricsRow{Pending: 3, OldestSeconds: 42}, nil
	}}
	for _, expected := range []string{want, "", want} {
		if got := m.Prometheus(); got != expected {
			t.Fatalf("queue metrics %q, want %q", got, expected)
		}
	}
	if calls != 3 {
		t.Fatalf("%d reads for three scrapes", calls)
	}
}
