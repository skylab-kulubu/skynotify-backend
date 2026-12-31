package database

import (
	"context"
	"strings"
	"testing"
)

// The bounce rates of the last days read the mails those days sent
// (idx_mail_queue_sent_at), not every mail ever sent. The days are counted
// from sent_at, whatever day the mail was queued.
func TestBounceRateReadsOnlyTheMailsSentInItsDays(t *testing.T) {
	db := lifecycleStore(t)
	ctx := context.Background()
	const task = "73000000-0000-4000-8000-000000000001"
	// 20,000 mails sent evenly over 500 days, all queued by a send made
	// before them: 1,200 in the last 30.
	for _, statement := range []string{
		`INSERT INTO mail_tasks (id, sent_by, body_variables) VALUES ('` + task + `', 'sub', '{}')`,
		`INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status, created_at, sent_at)
		 SELECT '` + task + `', 'A', 'a' || n || '@example.com', 'K', 'G', 'sent', now() - interval '501 days', now() - n * interval '36 minutes'
		 FROM generate_series(0, 19999) n`,
		`ANALYZE mail_queue, mail_tasks`,
	} {
		if _, err := db.Conn.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := db.Conn.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()

	plan := explained(t, conn, "EXPLAIN (ANALYZE, BUFFERS) "+bounceRate, 30)
	if !strings.Contains(plan, "idx_mail_queue_sent_at") {
		t.Errorf("the rates do not read idx_mail_queue_sent_at:\n%s", plan)
	}
	t.Logf("\n%s", plan)

	rate, err := db.BounceRate(ctx, 30)
	if err != nil || rate.Sent != 1200 {
		t.Fatalf("sent = %d, err %v; want 1200", rate.Sent, err)
	}
}
