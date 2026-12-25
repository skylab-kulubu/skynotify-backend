package migrations_test

import (
	"context"
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

const (
	beforePushDeliveries = uint(20261224120300)
	pushDeliveries       = uint(20261225090000)
)

// Up lets push into a type's channels next to inbox only; down takes it back
// out of every type with the deliveries, and up runs again.
func TestPushDeliveriesMigration(t *testing.T) {
	database := testpostgres.StartDatabase(t)
	ctx := context.Background()
	runner := migrationRunner(t, database.URL)
	if err := runner.Migrate(beforePushDeliveries); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `INSERT INTO notification_types (key, default_channels) VALUES ('event.updated', '{email,inbox}')`); err != nil {
		t.Fatal(err)
	}
	if err := runner.Migrate(pushDeliveries); err != nil {
		t.Fatalf("up: %v", err)
	}
	for _, refused := range []string{"{push}", "{email,push}", "{inbox,sms}", "{}"} {
		if _, err := database.Pool.Exec(ctx, `INSERT INTO notification_types (key, default_channels) VALUES ('event.refused', $1::text[])`, refused); err == nil {
			t.Errorf("accepted %s", refused)
		}
	}
	if _, err := database.Pool.Exec(ctx, `
		UPDATE notification_types SET default_channels = '{email,inbox,push}';
		INSERT INTO notification_type_revisions (type, revision, author_kind, snapshot)
		VALUES ('event.updated', 1, 'seed', '{"default_channels": ["email", "inbox"]}'), ('event.updated', 2, 'seed', '{"default_channels": ["email", "inbox", "push"]}');
		INSERT INTO notifications (id, type, sent_by, idempotency_key, request_sha256) VALUES ('80000000-0000-4000-8000-000000000001', 'event.updated', 'core', 'k1', 'x');
		INSERT INTO device_registrations (id, user_id, app, platform, token_kind, token, os_permission)
		VALUES ('82000000-0000-4000-8000-000000000001', gen_random_uuid(), 'skyapp', 'ios', 'fid', 't', 'granted');
		INSERT INTO push_deliveries (notification_id, device_id, user_id, title, body, data, expires_at)
		VALUES ('80000000-0000-4000-8000-000000000001', '82000000-0000-4000-8000-000000000001', gen_random_uuid(), 'x', '', '{}', now() + interval '3 days')`); err != nil {
		t.Fatal(err)
	}
	if err := runner.Migrate(beforePushDeliveries); err != nil {
		t.Fatalf("down: %v", err)
	}
	var channels string
	var table bool
	if err := database.Pool.QueryRow(ctx, `SELECT default_channels::text, to_regclass('push_deliveries') IS NOT NULL FROM notification_types`).Scan(&channels, &table); err != nil || channels != "{email,inbox}" || table {
		t.Errorf("after down: channels %s, table %v, %v", channels, table, err)
	}
	var kept int
	if err := database.Pool.QueryRow(ctx, `SELECT count(*) FROM notification_type_revisions WHERE snapshot = '{"default_channels": ["email", "inbox"]}'`).Scan(&kept); err != nil || kept != 2 {
		t.Errorf("after down: %d revisions without push, %v; want 2", kept, err)
	}
	if err := runner.Migrate(pushDeliveries); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
