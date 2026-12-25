package migrations_test

import (
	"context"
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

// The migrations of scheduled sends, of the index that finds the due ones, and
// of their revision and their cancelled status.
const (
	beforeMailTaskSchedule = uint(20261223100000)
	mailTaskSchedule       = uint(20261223120000)
	mailTasksScheduleDue   = uint(20261223120100)
	mailTaskRevision       = uint(20261223120200)
)

// Up leaves the sends there are as they read before, refuses a schedule that
// says two things at once, and the image of before can go on writing sends.
// Down is what an operator runs when the feature goes: the sends still waiting
// must not turn into mail to nobody that "failed" a minute ago, so they are
// cancelled, and everything else stays.
func TestMailTaskSchedule(t *testing.T) {
	database := testpostgres.StartDatabase(t)
	ctx := context.Background()
	runner := migrationRunner(t, database.URL)
	if err := runner.Migrate(beforeMailTaskSchedule); err != nil {
		t.Fatalf("migrate to %d: %v", beforeMailTaskSchedule, err)
	}
	exec := func(query string) error {
		_, err := database.Pool.Exec(ctx, query)
		return err
	}
	// What the image of before writes: a send without rows, one with.
	const oldImage = `
		WITH send AS (INSERT INTO mail_tasks (sent_by, body_variables, created_at) VALUES ('old', '{}', now() - interval '1 hour') RETURNING id)
		INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status)
		SELECT id, 'A', 'a@example.com', 'x', 'x', 'sent' FROM send;
		INSERT INTO mail_tasks (sent_by, body_variables) VALUES ('new', '{}')`
	statuses := func(when string, want map[string]int) {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `SELECT mail_task_status(id), count(*) FROM mail_tasks GROUP BY 1`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		got := map[string]int{}
		for rows.Next() {
			var status string
			var n int
			if err := rows.Scan(&status, &n); err != nil {
				t.Fatal(err)
			}
			got[status] = n
		}
		if len(got) != len(want) {
			t.Errorf("%s the sends read %v, want %v", when, got, want)
		}
		for status, n := range want {
			if got[status] != n {
				t.Errorf("%s the sends read %v, want %v", when, got, want)
				break
			}
		}
	}
	if err := exec(oldImage); err != nil {
		t.Fatal(err)
	}
	statuses("before", map[string]int{"sent": 1, "sending": 1})

	if err := runner.Migrate(mailTasksScheduleDue); err != nil {
		t.Fatalf("up: %v", err)
	}
	statuses("after up", map[string]int{"sent": 1, "sending": 1})
	if err := exec(oldImage); err != nil {
		t.Fatalf("the image of before cannot write a send: %v", err)
	}
	var valid bool
	if err := database.Pool.QueryRow(ctx, `SELECT indisvalid FROM pg_index WHERE indexrelid = 'idx_mail_tasks_schedule_due'::regclass`).Scan(&valid); err != nil || !valid {
		t.Fatalf("the index of due sends: valid %v, %v", valid, err)
	}
	for name, query := range map[string]string{
		"a state without a time":        `INSERT INTO mail_tasks (sent_by, body_variables, schedule_state) VALUES ('x', '{}', 'fired')`,
		"a time without a state":        `INSERT INTO mail_tasks (sent_by, body_variables, scheduled_at) VALUES ('x', '{}', now())`,
		"waiting and due never":         `INSERT INTO mail_tasks (sent_by, body_variables, scheduled_at, schedule_state) VALUES ('x', '{}', now(), 'scheduled')`,
		"over and still due":            `INSERT INTO mail_tasks (sent_by, body_variables, scheduled_at, schedule_state, schedule_due_at) VALUES ('x', '{}', now(), 'cancelled', now())`,
		"firing and taken by nobody":    `INSERT INTO mail_tasks (sent_by, body_variables, scheduled_at, schedule_state, schedule_due_at) VALUES ('x', '{}', now(), 'firing', now())`,
		"an unknown state":              `INSERT INTO mail_tasks (sent_by, body_variables, scheduled_at, schedule_state) VALUES ('x', '{}', now(), 'maybe')`,
		"an event given up for nothing": `INSERT INTO mail_task_events (task_id, kind) SELECT id, 'schedule_failed' FROM mail_tasks LIMIT 1`,
	} {
		if err := exec(query); err == nil {
			t.Errorf("%s was written", name)
		}
	}
	if err := exec(`
		INSERT INTO mail_tasks (sent_by, body_variables, scheduled_at, schedule_state, schedule_due_at, schedule_claimed_by, schedule_claimed_at) VALUES
		    ('waiting', '{}', now() + interval '1 day', 'scheduled', now() + interval '1 day', NULL, NULL),
		    ('firing', '{}', now(), 'firing', now(), 'replica', now()),
		    ('given up', '{}', now(), 'fire_failed', NULL, NULL, NULL);
		INSERT INTO mail_task_events (task_id, kind, scheduled_at) SELECT id, 'scheduled', scheduled_at FROM mail_tasks WHERE sent_by = 'waiting';
		INSERT INTO mail_task_events (task_id, kind, reason) SELECT id, 'schedule_failed', 'audience_empty' FROM mail_tasks WHERE sent_by = 'given up';
		INSERT INTO mail_engine_events (kind) VALUES ('schedule_fired'), ('schedule_fire_failed')`); err != nil {
		t.Fatal(err)
	}
	statuses("with schedules", map[string]int{"sent": 2, "sending": 2, "scheduled": 2, "fire_failed": 1})

	if err := runner.Steps(-2); err != nil {
		t.Fatalf("down: %v", err)
	}
	var cancelled, events int
	var gone bool
	if err := database.Pool.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM mail_tasks WHERE sent_by IN ('waiting', 'firing') AND cancelled_at IS NOT NULL),
		       (SELECT count(*) FROM mail_task_events WHERE kind IN ('scheduled', 'schedule_failed')),
		       to_regclass('idx_mail_tasks_schedule_due') IS NULL
		           AND NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'mail_tasks' AND column_name LIKE '%schedule%')`).
		Scan(&cancelled, &events, &gone); err != nil {
		t.Fatal(err)
	}
	if cancelled != 2 || events != 2 || !gone {
		t.Errorf("after down: %d of the 2 waiting sends cancelled, %d of 2 events kept, columns and index gone %v", cancelled, events, gone)
	}
	if err := runner.Migrate(mailTasksScheduleDue); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if mailTaskSchedule >= mailTasksScheduleDue {
		t.Error("the index comes before its columns")
	}

	// A send cancelled before its time failed, until it has a status of its
	// own; the sends there are start at revision 1, and so do those the image
	// of before writes.
	if err := exec(`INSERT INTO mail_tasks (sent_by, body_variables, scheduled_at, schedule_state, cancelled_at) VALUES ('cancelled', '{}', now() + interval '1 day', 'cancelled', now())`); err != nil {
		t.Fatal(err)
	}
	status := func() string {
		t.Helper()
		var status string
		if err := database.Pool.QueryRow(ctx, `SELECT mail_task_status(id) FROM mail_tasks WHERE sent_by = 'cancelled'`).Scan(&status); err != nil {
			t.Fatal(err)
		}
		return status
	}
	if got := status(); got != "failed" {
		t.Errorf("before the status a cancelled send reads %s", got)
	}
	if err := runner.Migrate(mailTaskRevision); err != nil {
		t.Fatalf("up to the revision: %v", err)
	}
	if got := status(); got != "cancelled" {
		t.Errorf("a cancelled send reads %s", got)
	}
	if err := exec(oldImage); err != nil {
		t.Fatalf("the image of before cannot write a send: %v", err)
	}
	var others int
	if err := database.Pool.QueryRow(ctx, `SELECT count(*) FROM mail_tasks WHERE schedule_revision <> 1`).Scan(&others); err != nil || others != 0 {
		t.Errorf("%d sends are at another revision than 1 (%v)", others, err)
	}
	if err := runner.Steps(-1); err != nil {
		t.Fatalf("down from the revision: %v", err)
	}
	if got := status(); got != "failed" {
		t.Errorf("after down a cancelled send reads %s", got)
	}
	if err := database.Pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_name = 'mail_tasks' AND column_name = 'schedule_revision'`).Scan(&others); err != nil || others != 0 {
		t.Errorf("after down the revision is still there (%v)", err)
	}
}
