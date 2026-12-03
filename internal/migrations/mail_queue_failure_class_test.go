package migrations_test

import (
	"context"
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

// The migration that gives a failed row its class and a bulk row its send
// start (motor 04), and the one before it.
const (
	beforeFailureClass = uint(20261202170000)
	failureClass       = uint(20261202190000)
)

// Rows failed before the column have no class; reports read it from their
// error with mail_failure_class(), a reason no rule knows being permanent. A
// new row may only carry one of the eight classes (the CHECK is NOT VALID: no
// row is scanned). An uncertain row makes its send read failed. Down drops
// the columns and the function, and an image from before writes its rows as
// it always has.
func TestFailedRowsReadTheirClass(t *testing.T) {
	database := testpostgres.StartDatabase(t)
	ctx := context.Background()
	runner := migrationRunner(t, database.URL)
	if err := runner.Migrate(beforeFailureClass); err != nil {
		t.Fatalf("migrate to %d: %v", beforeFailureClass, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO mail_tasks (id, sent_by, body_variables) VALUES
		    ('71000000-0000-4000-8000-000000000001', 'sub', '{}'),
		    ('71000000-0000-4000-8000-000000000002', 'sub', '{}')`); err != nil {
		t.Fatal(err)
	}
	legacy := map[string]string{
		"smtp_rejected: RCPT TO 550 5.1.1":    "permanent",
		"smtp_deferred: RCPT TO 451 4.3.0":    "transient",
		"graph_deferred: 503":                 "transient",
		"send failed: connection reset":       "transient",
		"suppressed: dsn 5.1.10":              "suppressed",
		"suppressed: unsubscribed":            "preference",
		"preference: opted_out":               "preference",
		"cancelled":                           "cancelled",
		"render subject: template: executing": "render",
		"reserved_domain: not sent":           "reserved",
		"restore: gönderilmedi":               "permanent",
		"something nobody wrote down":         "permanent",
	}
	for reason := range legacy {
		if _, err := database.Pool.Exec(ctx, `
			INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status, error)
			VALUES ('71000000-0000-4000-8000-000000000001', 'A', 'a@yildizskylab.com', 'K', 'G', 'failed', $1)`, reason); err != nil {
			t.Fatal(err)
		}
	}

	if err := runner.Migrate(failureClass); err != nil {
		t.Fatalf("up: %v", err)
	}
	rows, err := database.Pool.Query(ctx, `
		SELECT error, failure_class IS NULL, mail_failure_class(error)
		FROM mail_queue WHERE task_id = '71000000-0000-4000-8000-000000000001'`)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for rows.Next() {
		var reason, class string
		var unclassed bool
		if err := rows.Scan(&reason, &unclassed, &class); err != nil {
			t.Fatal(err)
		}
		seen++
		if !unclassed {
			t.Errorf("%q: backfilled, want no class on a row from before", reason)
		}
		if class != legacy[reason] {
			t.Errorf("mail_failure_class(%q) = %s, want %s", reason, class, legacy[reason])
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if seen != len(legacy) {
		t.Fatalf("read %d rows, want %d", seen, len(legacy))
	}

	var notValid, pinned, immutable bool
	if err := database.Pool.QueryRow(ctx, `
		SELECT NOT c.convalidated,
		       EXISTS (SELECT 1 FROM unnest(p.proconfig) AS setting WHERE setting = 'search_path=pg_catalog, public'),
		       p.provolatile = 'i'
		FROM pg_constraint c, pg_proc p
		WHERE c.conname = 'mail_queue_failure_class_check'
		  AND p.oid = 'mail_failure_class(text)'::regprocedure`).Scan(&notValid, &pinned, &immutable); err != nil {
		t.Fatal(err)
	}
	if !notValid || !pinned || !immutable {
		t.Errorf("check NOT VALID %v, function pinned %v, immutable %v; want all", notValid, pinned, immutable)
	}
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status, error, failure_class)
		VALUES ('71000000-0000-4000-8000-000000000002', 'B', 'b@yildizskylab.com', 'K', 'G', 'failed', 'x', 'nonsense')`); err == nil {
		t.Error("a row with an unknown class was written")
	}
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status, error, failure_class, priority, send_started_at)
		VALUES ('71000000-0000-4000-8000-000000000002', 'B', 'b@yildizskylab.com', 'K', 'G', 'failed', 'uncertain: lease_expired', 'uncertain', 0, NOW()),
		       ('71000000-0000-4000-8000-000000000002', 'C', 'c@yildizskylab.com', 'K', 'G', 'sent', NULL, NULL, 0, NOW())`); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := database.Pool.QueryRow(ctx, `SELECT mail_task_status('71000000-0000-4000-8000-000000000002')`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "failed" {
		t.Errorf("a send with an uncertain recipient reads %q, want failed", status)
	}

	if err := runner.Migrate(beforeFailureClass); err != nil {
		t.Fatalf("down: %v", err)
	}
	var columns, functions int
	if err := database.Pool.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM information_schema.columns
		        WHERE table_name = 'mail_queue' AND column_name IN ('failure_class', 'send_started_at')),
		       (SELECT count(*) FROM pg_proc WHERE proname = 'mail_failure_class')`).Scan(&columns, &functions); err != nil {
		t.Fatal(err)
	}
	if columns != 0 || functions != 0 {
		t.Errorf("after down: %d columns, %d functions left, want none", columns, functions)
	}
	// An image from before writes a failed row as ever.
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status, error)
		VALUES ('71000000-0000-4000-8000-000000000002', 'D', 'd@yildizskylab.com', 'K', 'G', 'failed', 'cancelled')`); err != nil {
		t.Errorf("after down, an old image's failed row: %v", err)
	}
	if err := runner.Migrate(failureClass); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
