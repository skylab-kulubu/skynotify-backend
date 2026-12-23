package migrations_test

import (
	"context"
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

const (
	beforeNotificationTypeRevisions = uint(20261223100000)
	notificationTypeRevisions       = uint(20261223130000)
)

// Up gives every type revision 1, the seed's, as it is; down takes the
// history away and leaves the types and their texts.
func TestNotificationTypeRevisionsStartWithTheTypesAsTheyAre(t *testing.T) {
	database := testpostgres.StartDatabase(t)
	ctx := context.Background()
	runner := migrationRunner(t, database.URL)
	if err := runner.Migrate(beforeNotificationTypeRevisions); err != nil {
		t.Fatalf("migrate to %d: %v", beforeNotificationTypeRevisions, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO notification_types (key, category, required, default_channels, lane)
		VALUES ('event.cancelled', 'events', false, '{email,inbox}', 'bulk'), ('core.certificate', NULL, true, '{email}', 'system');
		INSERT INTO notification_variants (type, channel, title, link) VALUES ('event.cancelled', 'inbox', '{{.EventName}} iptal', '/events')`); err != nil {
		t.Fatal(err)
	}
	if err := runner.Migrate(notificationTypeRevisions); err != nil {
		t.Fatalf("up: %v", err)
	}
	for _, check := range []struct{ query, want string }{
		{`SELECT string_agg(key || ' ' || revision || ' ' || seeded_revision || ' ' || (operator_changed_at IS NULL), ', ' ORDER BY key) FROM notification_types`,
			"core.certificate 1 1 true, event.cancelled 1 1 true"},
		{`SELECT string_agg(type || ' ' || revision || ' ' || author_kind, ', ' ORDER BY type) FROM notification_type_revisions`,
			"core.certificate 1 seed, event.cancelled 1 seed"},
		{`SELECT snapshot::text FROM notification_type_revisions WHERE type = 'event.cancelled'`,
			`{"lane": "bulk", "inbox": {"link": "/events", "title": "{{.EventName}} iptal", "summary": ""}, "category": "events", "required": false, "default_channels": ["email", "inbox"], "sample_variables": null}`},
		{`SELECT snapshot::text FROM notification_type_revisions WHERE type = 'core.certificate'`,
			`{"lane": "system", "inbox": null, "category": null, "required": true, "default_channels": ["email"], "sample_variables": null}`},
	} {
		var got string
		if err := database.Pool.QueryRow(ctx, check.query).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != check.want {
			t.Errorf("%s\n got %s\nwant %s", check.query, got, check.want)
		}
	}
	if _, err := database.Pool.Exec(ctx, `INSERT INTO notification_type_revisions (type, revision, author_kind, snapshot) VALUES ('core.certificate', 2, 'robot', '{}')`); err == nil {
		t.Error("an author that is neither the seed nor an operator was accepted")
	}

	if err := runner.Migrate(beforeNotificationTypeRevisions); err != nil {
		t.Fatalf("down: %v", err)
	}
	var left int
	if err := database.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM notification_types) + (SELECT count(*) FROM notification_variants)`).Scan(&left); err != nil || left != 3 {
		t.Errorf("types and texts left = %d (%v), want 3", left, err)
	}
}
