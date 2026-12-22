package database

import (
	"context"
	"testing"
)

// The sender engine's events are kept 90 days, then the content sweep's step
// deletes them, a batch at a time.
func TestEngineEventsAreKeptNinetyDays(t *testing.T) {
	s := lifecycleStore(t)
	ctx := context.Background()
	if _, err := s.Conn.Exec(ctx, `
		INSERT INTO mail_engine_events (kind, created_at) VALUES
		    ('throttle', now() - interval '91 days'),
		    ('uncertain', now() - interval '1 year'),
		    ('failure_pause', now() - interval '89 days'),
		    ('retry_requested', now())`); err != nil {
		t.Fatal(err)
	}
	deleted, err := s.DeleteMailEngineEvents(ctx, 90, 1)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 2 {
		t.Errorf("deleted %d, want the two older than 90 days", deleted)
	}
	if n := queryCount(t, s, `SELECT count(*) FROM mail_engine_events WHERE created_at > now() - interval '90 days'`); n != 2 {
		t.Errorf("%d events within 90 days left, want 2", n)
	}
}
