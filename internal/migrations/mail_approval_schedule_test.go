package migrations_test

import (
	"context"
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

const (
	beforeApprovalSchedule = uint(20261224110200)
	approvalSchedule       = uint(20261224120300)
)

// Up leaves the requests there are to go out at their approval. Down expires
// the ones that would go out at another time than they say, or never: the
// undecided with a time and the approved that wait. The rest stay as they are,
// their history included.
func TestMailApprovalSchedule(t *testing.T) {
	database := testpostgres.StartDatabase(t)
	ctx := context.Background()
	runner := migrationRunner(t, database.URL)
	if err := runner.Migrate(beforeApprovalSchedule); err != nil {
		t.Fatalf("migrate to %d: %v", beforeApprovalSchedule, err)
	}
	must := func(query string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	count := func(query string) (n int) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, query).Scan(&n); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return n
	}
	request := func(n, state, columns, values string) string {
		return `INSERT INTO mail_approvals (id, submitter_sub, state, template_id, template_version_id, mail_list_id, body_variables,
		                                    created_at, submitted_at, deadline_at, updated_at` + columns + `)
			SELECT '60000000-0000-4000-8000-0000000000f` + n + `', 'x', '` + state + `', v.template_id, v.id, gen_random_uuid(), '{}', now(), now(), now() + interval '7 days', now()` + values + `
			FROM template_versions v LIMIT 1`
	}
	must(`WITH t AS (INSERT INTO templates (name, subject, html_content, plain_text_content, react_email_content) VALUES ('x', 'x', 'x', 'x', '') RETURNING id)
		INSERT INTO template_versions (template_id, seq, name, subject, html_source, main_mode, html_content, plain_text_content, author_kind)
		SELECT id, 1, 'x', 'x', 'x', 'html', 'x', 'x', 'operator' FROM t`)
	must(request("1", "pending", "", ""))

	if err := runner.Migrate(approvalSchedule); err != nil {
		t.Fatalf("up: %v", err)
	}
	if n := count(`SELECT count(*) FROM mail_approvals WHERE scheduled_at IS NULL AND schedule_state IS NULL AND fire_attempts = 0`); n != 1 {
		t.Error("the request of before got a time")
	}
	if n := count(`SELECT count(*) FROM pg_constraint WHERE convalidated AND (conname LIKE 'mail_approvals_schedule%' OR conname = 'mail_approval_events_actor')`); n != 5 {
		t.Errorf("%d of the 5 checks are validated", n)
	}
	const waiting = ", scheduled_at, schedule_state, schedule_due_at, approved_hash"
	for name, query := range map[string]string{
		"an unapproved one that waits":  request("9", "pending", waiting, ", now(), 'scheduled', now(), '\\x00'"),
		"one that waits without a hash": request("9", "approved", waiting, ", now(), 'scheduled', now(), NULL"),
		"one that waits without a due":  request("9", "approved", waiting, ", now(), 'scheduled', NULL, '\\x00'"),
		"a state without a time":        request("9", "approved", waiting, ", NULL, 'fired', NULL, NULL"),
		"an unknown state":              request("9", "approved", waiting, ", now(), 'x', NULL, NULL"),
		"a cancel by nobody": `INSERT INTO mail_approval_events (approval_id, seq, kind, created_at)
			VALUES ('60000000-0000-4000-8000-0000000000f1', 1, 'cancelled', now())`,
	} {
		if _, err := database.Pool.Exec(ctx, query); err == nil {
			t.Errorf("%s is accepted", name)
		}
	}
	must(request("2", "pending", ", scheduled_at", ", now() + interval '1 day'"))
	must(request("3", "approved", waiting, ", now(), 'scheduled', now(), '\\x00'"))
	must(request("4", "approved", waiting, ", now(), 'cancelled', NULL, '\\x00'"))
	must(request("5", "rejected", ", scheduled_at", ", now()"))
	must(`INSERT INTO mail_approval_events (approval_id, seq, kind, actor_sub, created_at) VALUES
		('60000000-0000-4000-8000-0000000000f3', 1, 'approved', 'x', now()),
		('60000000-0000-4000-8000-0000000000f4', 1, 'dropped', NULL, now()),
		('60000000-0000-4000-8000-0000000000f4', 2, 'cancelled', 'x', now())`)

	if err := runner.Migrate(beforeApprovalSchedule); err != nil {
		t.Fatalf("down: %v", err)
	}
	if n := count(`SELECT count(*) FROM mail_approvals a JOIN mail_approval_events e ON e.approval_id = a.id
		WHERE a.id::text LIKE '%f3' AND a.state = 'expired' AND e.seq = 2 AND e.kind = 'expired' AND e.actor_sub IS NULL`); n != 1 {
		t.Error("the approved request that waited is not expired in its history")
	}
	if n := count(`SELECT count(*) FROM mail_approvals WHERE state = 'expired'`); n != 2 {
		t.Errorf("%d requests expired, want the 2 with a time to come", n)
	}
	if n := count(`SELECT count(*) FROM information_schema.columns WHERE table_name = 'mail_approvals'
		AND column_name IN ('scheduled_at', 'schedule_state', 'schedule_due_at', 'fire_attempts', 'fire_error', 'fired_at', 'approved_hash')`); n != 0 {
		t.Errorf("after down %d columns are left", n)
	}
	if err := runner.Migrate(approvalSchedule); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
