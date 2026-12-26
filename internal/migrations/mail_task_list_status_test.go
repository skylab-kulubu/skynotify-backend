package migrations_test

import (
	"context"
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

// The migration that keeps a send whose every recipient was skipped apart
// from the failed ones in the list and the counts.
const mailTaskListStatus = uint(20261226030000)

// Up: a send is listed under its status, but one with only skipped recipients
// under skipped; mail_task_status() still says failed for it. Down drops the
// function and leaves mail_task_status() as it was.
func TestASendWithOnlySkippedRecipientsIsListedApart(t *testing.T) {
	database := testpostgres.StartDatabase(t)
	ctx := context.Background()
	runner := migrationRunner(t, database.URL)
	if err := runner.Migrate(mailTaskListStatus); err != nil {
		t.Fatalf("up: %v", err)
	}
	for name, tc := range map[string]struct {
		rows         [][2]any
		status, list string
	}{
		"every kind of skip": {[][2]any{{"failed", "reserved_domain: x"}, {"failed", "suppressed: same_person"}, {"failed", "suppressed: dsn 5.1.1"},
			{"failed", "preference: opted_out"}, {"failed", "preference: inactive"}, {"failed", "preference: ambiguous"}, {"failed", "cancelled"}}, "failed", "skipped"},
		"one was tried":       {[][2]any{{"failed", "cancelled"}, {"failed", "smtp_rejected: RCPT TO 550 5.1.1"}}, "failed", "failed"},
		"no reason kept":      {[][2]any{{"failed", nil}}, "failed", "failed"},
		"core did not answer": {[][2]any{{"failed", "preference: unavailable"}}, "failed", "failed"},
		"one went out":        {[][2]any{{"failed", "cancelled"}, {"sent", nil}}, "sent", "sent"},
		"one waits":           {[][2]any{{"failed", "cancelled"}, {"pending", nil}}, "sending", "sending"},
		"nobody was queued":   {nil, "failed", "failed"},
	} {
		var id string
		if err := database.Pool.QueryRow(ctx, `INSERT INTO mail_tasks (sent_by, body_variables, created_at) VALUES ('sub', '{}', now() - interval '1 hour') RETURNING id::text`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		for _, row := range tc.rows {
			if _, err := database.Pool.Exec(ctx, `INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status, error)
				VALUES ($1, 'A', 'a@ornek.example.net', '', '', $2, $3)`, id, row[0], row[1]); err != nil {
				t.Fatal(err)
			}
		}
		var status, list string
		if err := database.Pool.QueryRow(ctx, `SELECT mail_task_status($1), mail_task_list_status($1)`, id).Scan(&status, &list); err != nil {
			t.Fatal(err)
		}
		if status != tc.status || list != tc.list {
			t.Errorf("%s: status %s, listed under %s; want %s and %s", name, status, list, tc.status, tc.list)
		}
	}

	if err := runner.Steps(-1); err != nil {
		t.Fatalf("down: %v", err)
	}
	var kept, dropped bool
	if err := database.Pool.QueryRow(ctx, `SELECT to_regprocedure('mail_task_status(uuid)') IS NOT NULL, to_regprocedure('mail_task_list_status(uuid)') IS NULL`).Scan(&kept, &dropped); err != nil || !kept || !dropped {
		t.Errorf("after down: mail_task_status kept %v, mail_task_list_status dropped %v (%v)", kept, dropped, err)
	}
}
