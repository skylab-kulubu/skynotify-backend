package migrations_test

import (
	"context"
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

const (
	beforeApprovalChannels = uint(20261223190000)
	approvalChannels       = uint(20261224100100)
)

// Up leaves the requests there are as mail and the image of before goes on
// writing them. Down expires the undecided request to the inbox alone, which
// would go out as mail, and leaves every other as it was.
func TestMailApprovalChannels(t *testing.T) {
	database := testpostgres.StartDatabase(t)
	ctx := context.Background()
	runner := migrationRunner(t, database.URL)
	if err := runner.Migrate(beforeApprovalChannels); err != nil {
		t.Fatalf("migrate to %d: %v", beforeApprovalChannels, err)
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
	request := func(id, state, columns, values string) string {
		return `INSERT INTO mail_approvals (id, submitter_sub, state, template_id, template_version_id, mail_list_id, body_variables,
		                                    created_at, submitted_at, deadline_at, updated_at` + columns + `)
			SELECT '` + id + `', 'x', '` + state + `', v.template_id, v.id, gen_random_uuid(), '{}', now(), now(), now() + interval '7 days', now()` + values + `
			FROM template_versions v LIMIT 1`
	}
	must(`WITH t AS (INSERT INTO templates (name, subject, html_content, plain_text_content, react_email_content) VALUES ('x', 'x', 'x', 'x', '') RETURNING id)
		INSERT INTO template_versions (template_id, seq, name, subject, html_source, main_mode, html_content, plain_text_content, author_kind)
		SELECT id, 1, 'x', 'x', 'x', 'html', 'x', 'x', 'operator' FROM t`)
	must(request("60000000-0000-4000-8000-0000000000f1", "pending", "", ""))

	if err := runner.Migrate(approvalChannels); err != nil {
		t.Fatalf("up: %v", err)
	}
	must(request("60000000-0000-4000-8000-0000000000f2", "pending", "", ""))
	if n := count(`SELECT count(*) FROM mail_approvals WHERE channels = '{email}' AND inbox IS NULL`); n != 2 {
		t.Errorf("%d of the 2 requests of before go by mail alone", n)
	}
	if n := count(`SELECT count(*) FROM pg_constraint WHERE conname = 'mail_approvals_channels' AND convalidated`); n != 1 {
		t.Error("the check of the channels is not validated")
	}
	if _, err := database.Pool.Exec(ctx, request("60000000-0000-4000-8000-0000000000f3", "pending", ", channels", ", '{sms}'::text[]")); err == nil {
		t.Error("an unknown channel is accepted")
	}
	const text = `'{"title": "x", "summary": "", "link": null}'::jsonb`
	must(request("60000000-0000-4000-8000-0000000000f4", "pending", ", channels, inbox", ", '{inbox}'::text[], "+text))
	must(request("60000000-0000-4000-8000-0000000000f5", "returned", ", channels, inbox", ", '{email,inbox}'::text[], "+text))
	must(request("60000000-0000-4000-8000-0000000000f6", "rejected", ", channels, inbox", ", '{inbox}'::text[], "+text))
	must(`INSERT INTO mail_approval_events (approval_id, seq, kind, actor_sub, created_at)
		VALUES ('60000000-0000-4000-8000-0000000000f4', 1, 'submitted', 'x', now())`)

	if err := runner.Migrate(beforeApprovalChannels); err != nil {
		t.Fatalf("down: %v", err)
	}
	if n := count(`SELECT count(*) FROM mail_approvals a JOIN mail_approval_events e ON e.approval_id = a.id
		WHERE a.id = '60000000-0000-4000-8000-0000000000f4' AND a.state = 'expired' AND e.seq = 2 AND e.kind = 'expired' AND e.actor_sub IS NULL`); n != 1 {
		t.Error("the request to the inbox alone still waits to go out as mail")
	}
	if n := count(`SELECT count(*) FROM mail_approvals WHERE state = 'expired'`); n != 1 {
		t.Errorf("%d requests expired, want the 1", n)
	}
	if n := count(`SELECT count(*) FROM information_schema.columns WHERE table_name = 'mail_approvals' AND column_name IN ('channels', 'inbox')`); n != 0 {
		t.Errorf("after down %d columns are left", n)
	}
	if err := runner.Migrate(approvalChannels); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
