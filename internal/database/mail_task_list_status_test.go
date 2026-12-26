package database

import (
	"context"
	"testing"
)

// mail_task_list_status() repeats mail_task_status()'s body for speed. Over
// every mix of recipients tried, waiting and sent, without a skipped one, with
// one of each kind and with all of them, in every state of a send, the two say the same,
// but for a send whose every recipient was skipped on purpose: failed to the
// one, and cancelled, sent (it wrote inbox items) or skipped to the other. A
// rule changed in one of them alone fails here.
func TestMailTaskListStatusFollowsMailTaskStatus(t *testing.T) {
	db := lifecycleStore(t)
	ctx := context.Background()
	for _, sql := range []string{
		// Bit n of mix: whether the send has the recipient kinds' nth row.
		`CREATE TABLE test_kinds AS
		 SELECT * FROM (VALUES (0, 'failed', 'smtp_rejected: 550 5.1.1'), (1, 'failed', 'preference: unavailable'),
		                       (2, 'pending', NULL), (3, 'processing', NULL), (4, 'sent', NULL),
		                       (5, 'failed', 'reserved_domain: x'), (6, 'failed', 'suppressed: same_person'),
		                       (7, 'failed', 'preference: inactive'), (8, 'failed', 'cancelled')) AS k (bit, status, error)`,
		`CREATE TABLE test_cases AS
		 SELECT gen_random_uuid() AS id, mix, state, cancelled, written, age
		 FROM (SELECT tried | skipped AS mix
		       FROM generate_series(0, 31) AS tried, unnest(ARRAY [0, 32, 64, 128, 256, 480]) AS skipped) AS m,
		      (VALUES (NULL), ('scheduled'), ('firing'), ('fired'), ('fire_failed'), ('cancelled')) AS s (state),
		      (VALUES (false), (true)) AS c (cancelled),
		      (VALUES (0), (3)) AS w (written),
		      (VALUES (interval '1 second'), (interval '1 hour')) AS a (age)
		 -- How long ago matters only to a send without a recipient.
		 WHERE mix = 0 OR age = interval '1 hour'`,
		`INSERT INTO mail_tasks (id, sent_by, body_variables, created_at, schedule_state, scheduled_at, schedule_due_at,
		                         schedule_claimed_by, schedule_claimed_at, fired_at, cancelled_at, inbox_counts)
		 SELECT id, 'sub', '{}', now() - age, state, CASE WHEN state IS NOT NULL THEN now() END,
		        CASE WHEN state IN ('scheduled', 'firing') THEN now() END,
		        CASE WHEN state = 'firing' THEN 'test' END, CASE WHEN state = 'firing' THEN now() END,
		        CASE WHEN state = 'fired' THEN now() - age END, CASE WHEN cancelled THEN now() END,
		        CASE WHEN written > 0 THEN jsonb_build_object('written', written) END
		 FROM test_cases`,
		`INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status, error)
		 SELECT c.id, 'A', 'a' || k.bit || '@ornek.example.net', '', '', k.status::mail_queue_status, k.error
		 FROM test_cases c JOIN test_kinds k ON c.mix & (1 << k.bit) <> 0`,
	} {
		if _, err := db.Conn.Exec(ctx, sql); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	// The skipped rows are bits 5 to 8: only those, and at least one.
	rows, err := db.Conn.Query(ctx, `
		SELECT s.mix, s.state, s.cancelled, s.written, s.status, s.listed, s.want
		FROM (SELECT c.*, mail_task_status(c.id) AS status, mail_task_list_status(c.id) AS listed,
		             CASE WHEN c.mix = 0 OR c.mix & 31 <> 0 THEN mail_task_status(c.id)
		                  WHEN c.cancelled THEN 'cancelled'
		                  WHEN c.written > 0 THEN 'sent'
		                  ELSE 'skipped' END AS want
		      FROM test_cases c
		      OFFSET 0) s
		WHERE s.listed IS DISTINCT FROM s.want
		   OR (s.mix <> 0 AND s.mix & 31 = 0 AND s.status <> 'failed')
		LIMIT 10`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatal(err)
		}
		t.Errorf("mix, schedule_state, cancelled, inbox items, status, listed under, want: %v", values)
	}
	if rows.Err() != nil {
		t.Fatal(rows.Err())
	}
}
