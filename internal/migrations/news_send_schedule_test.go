package migrations_test

import (
	"context"
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

const (
	beforeNewsSchedules = uint(20261224100100)
	newsSchedules       = uint(20261224110200)
)

// Up: one live send per record and audience, a scheduled one from the start,
// one that could not go out no longer. Down cancels the News sends that have
// not gone out and leaves every other schedule.
func TestScheduledNewsSends(t *testing.T) {
	database := testpostgres.StartDatabase(t)
	ctx := context.Background()
	runner := migrationRunner(t, database.URL)
	if err := runner.Migrate(newsSchedules); err != nil {
		t.Fatalf("up: %v", err)
	}
	insert := func(sender, state, kind string) error {
		_, err := database.Pool.Exec(ctx, `
			INSERT INTO mail_tasks (sent_by, body_variables, scheduled_at, schedule_state, schedule_due_at,
			                        source_kind, source_ref, source_version, source_snapshot, source_audience)
			SELECT $1, '{}', now() + interval '1 day', $2, CASE WHEN $2 = 'scheduled' THEN now() + interval '1 day' END,
			       n.kind, CASE WHEN n.kind IS NOT NULL THEN 'news:yeni-donem' END, CASE WHEN n.kind IS NOT NULL THEN 3 END,
			       CASE WHEN n.kind IS NOT NULL THEN '{}'::jsonb END, CASE WHEN n.kind IS NOT NULL THEN 'members' END
			FROM (SELECT NULLIF($3, '') AS kind) n`, sender, state, kind)
		return err
	}
	for _, row := range [][3]string{{"given up", "fire_failed", "news"}, {"waiting", "scheduled", "news"}, {"given up again", "fire_failed", "news"}, {"list", "scheduled", ""}} {
		if err := insert(row[0], row[1], row[2]); err != nil {
			t.Fatalf("%s: %v", row[0], err)
		}
	}
	if err := insert("second", "scheduled", "news"); err == nil {
		t.Error("the record is scheduled twice to one audience")
	}

	if err := runner.Migrate(beforeNewsSchedules); err != nil {
		t.Fatalf("down: %v", err)
	}
	var cancelled, waiting, indexes int
	if err := database.Pool.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM mail_tasks WHERE source_kind = 'news' AND schedule_state = 'cancelled' AND cancelled_at IS NOT NULL AND schedule_due_at IS NULL),
		       (SELECT count(*) FROM mail_tasks WHERE sent_by = 'list' AND schedule_state = 'scheduled'),
		       (SELECT count(*) FROM pg_index WHERE indexrelid = to_regclass('idx_mail_tasks_news_audience_open') AND indisvalid)
		           - (SELECT count(*) FROM pg_indexes WHERE indexname = 'idx_mail_tasks_news_audience_live')`).
		Scan(&cancelled, &waiting, &indexes); err != nil {
		t.Fatal(err)
	}
	if cancelled != 3 || waiting != 1 || indexes != 1 {
		t.Errorf("after down: %d News sends cancelled, %d list send waiting, indexes %d; want 3, 1, 1", cancelled, waiting, indexes)
	}
	if err := runner.Migrate(newsSchedules); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
