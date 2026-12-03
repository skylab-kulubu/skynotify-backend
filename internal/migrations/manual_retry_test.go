package migrations_test

import (
	"context"
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

// The migration of retrying a send's failures (motor 05).
const manualRetry = uint(20261203120000)

// Up gives every row manual_retries 0 and no last_failure, every send 0
// rounds, refuses a fourth retry of a row, and lets the events record a retry
// (retry_requested, reason null or with_uncertain) while a pause still needs
// its reason and no other kind takes one. Down drops the columns and leaves
// the events' checks wide: a retry_requested event written meanwhile can
// still be changed (Account erasure replaces its actor). Up runs again.
func TestManualRetryColumnsAndEvents(t *testing.T) {
	database := testpostgres.StartDatabase(t)
	ctx := context.Background()
	runner := migrationRunner(t, database.URL)
	if err := runner.Migrate(variableLabels); err != nil {
		t.Fatalf("migrate to %d: %v", variableLabels, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO mail_tasks (id, sent_by, body_variables) VALUES ('72000000-0000-4000-8000-000000000001', 'sub', '{}');
		INSERT INTO mail_queue (id, task_id, recipient_full_name, recipient_email, subject, body, status, error)
		VALUES ('72000000-0000-4000-8000-0000000000a1', '72000000-0000-4000-8000-000000000001', 'A', 'a@yildizskylab.com', 'K', 'G', 'failed', 'send failed: reset');
		INSERT INTO mail_task_events (task_id, kind, reason, actor_sub) VALUES ('72000000-0000-4000-8000-000000000001', 'paused', 'operator', 'sub');`); err != nil {
		t.Fatal(err)
	}

	if err := runner.Migrate(manualRetry); err != nil {
		t.Fatalf("up: %v", err)
	}
	var manual, rounds int
	var lastGone bool
	if err := database.Pool.QueryRow(ctx, `
		SELECT q.manual_retries, q.last_failure IS NULL, t.retry_rounds
		FROM mail_queue q JOIN mail_tasks t ON t.id = q.task_id`).Scan(&manual, &lastGone, &rounds); err != nil {
		t.Fatal(err)
	}
	if manual != 0 || !lastGone || rounds != 0 {
		t.Errorf("a row from before: manual_retries %d, last_failure gone %v, retry_rounds %d; want 0, true, 0", manual, lastGone, rounds)
	}
	if _, err := database.Pool.Exec(ctx, `UPDATE mail_queue SET manual_retries = 4`); err == nil {
		t.Error("a row was put back a fourth time")
	}
	for _, event := range []struct {
		kind, reason string
		ok           bool
	}{
		{"retry_requested", "", true},
		{"retry_requested", "with_uncertain", true},
		{"retry_requested", "operator", false},
		{"paused", "", false},
		{"paused", "with_uncertain", false},
		{"resumed", "with_uncertain", false},
		{"nonsense", "", false},
	} {
		_, err := database.Pool.Exec(ctx, `
			INSERT INTO mail_task_events (task_id, kind, reason, actor_sub, count)
			VALUES ('72000000-0000-4000-8000-000000000001', $1, NULLIF($2, ''), 'sub', 3)`, event.kind, event.reason)
		if (err == nil) != event.ok {
			t.Errorf("event %s reason %q: written %v, want %v (%v)", event.kind, event.reason, err == nil, event.ok, err)
		}
	}

	if err := runner.Migrate(variableLabels); err != nil {
		t.Fatalf("down: %v", err)
	}
	var columns int
	if err := database.Pool.QueryRow(ctx, `
		SELECT count(*) FROM information_schema.columns
		WHERE (table_name = 'mail_queue' AND column_name IN ('manual_retries', 'last_failure'))
		   OR (table_name = 'mail_tasks' AND column_name = 'retry_rounds')`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if columns != 0 {
		t.Errorf("after down: %d columns left, want none", columns)
	}
	if tag, err := database.Pool.Exec(ctx, `
		UPDATE mail_task_events SET actor_sub = 'deleted', actor_name = 'Silinmiş kullanıcı' WHERE kind = 'retry_requested'`); err != nil || tag.RowsAffected() != 2 {
		t.Errorf("after down, erasing a retry's actor: %v rows, %v; want the 2 retry events changed", tag.RowsAffected(), err)
	}
	if err := runner.Migrate(manualRetry); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
