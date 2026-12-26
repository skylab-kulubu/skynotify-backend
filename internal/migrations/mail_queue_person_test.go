package migrations_test

import (
	"context"
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

// The migrations that give a queue row its person, and the one before them.
const (
	beforeMailQueuePerson = uint(20261226010000)
	mailQueuePerson       = uint(20261226020100)
)

// A send has one row a person, and as many as it likes without one; another
// send has its own. Down drops the person, and a row held for the person's
// other address reads preference, the class it had before.
func TestASendHasOneRowAPerson(t *testing.T) {
	database := testpostgres.StartDatabase(t)
	ctx := context.Background()
	runner := migrationRunner(t, database.URL)
	if err := runner.Migrate(mailQueuePerson); err != nil {
		t.Fatalf("migrate to %d: %v", mailQueuePerson, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO mail_tasks (id, sent_by, body_variables) VALUES
		    ('72000000-0000-4000-8000-000000000001', 'sub', '{}'),
		    ('72000000-0000-4000-8000-000000000002', 'sub', '{}')`); err != nil {
		t.Fatal(err)
	}
	const insert = `INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status, error, failure_class, person_sub)
		VALUES ($1::uuid, 'A', 'a@yildizskylab.com', 'K', 'G', $2::mail_queue_status, $3, $4, $5::uuid)`
	const first, second, deniz = "72000000-0000-4000-8000-000000000001", "72000000-0000-4000-8000-000000000002", "7d3c1f6e-0000-4000-8000-000000000001"
	for _, row := range [][]any{
		{first, "sent", nil, nil, deniz}, {second, "sent", nil, nil, deniz}, {first, "sent", nil, nil, nil},
		{first, "failed", "suppressed: same_person", "same_person", nil},
	} {
		if _, err := database.Pool.Exec(ctx, insert, row...); err != nil {
			t.Fatalf("%v: %v", row, err)
		}
	}
	if _, err := database.Pool.Exec(ctx, insert, first, "sent", nil, nil, deniz); err == nil {
		t.Error("a second row of the send went to the same person")
	}

	if err := runner.Migrate(beforeMailQueuePerson); err != nil {
		t.Fatalf("down: %v", err)
	}
	var class string
	if err := database.Pool.QueryRow(ctx, `SELECT failure_class FROM mail_queue WHERE status = 'failed'`).Scan(&class); err != nil || class != "preference" {
		t.Errorf("after down the held row reads %q, %v; want preference", class, err)
	}
	if err := runner.Migrate(mailQueuePerson); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
