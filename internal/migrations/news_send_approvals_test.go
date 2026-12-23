package migrations_test

import (
	"context"
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

const (
	beforeNewsSendApprovals = uint(20261223150000)
	newsSendApprovals       = uint(20261223190000)
)

// Up adds the table: one approval a send, a key once per caller, only the
// values the API knows; an image from before still writes its News sends;
// down takes it out, and up runs again.
func TestNewsSendApprovalsMigration(t *testing.T) {
	database := testpostgres.StartDatabase(t)
	ctx := context.Background()
	runner := migrationRunner(t, database.URL)
	if err := runner.Migrate(newsSendApprovals); err != nil {
		t.Fatalf("up: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO templates (id, name, subject, html_content, plain_text_content, react_email_content)
		VALUES ('10000000-0000-4000-8000-000000000001', 'Haber', 'k', 'g', 'g', '');
		INSERT INTO mail_tasks (id, sent_by, template_id, body_variables, source_kind, source_ref, source_version, source_snapshot, source_audience, source_counts)
		SELECT ('40000000-0000-4000-8000-00000000000' || n)::uuid, 'core', '10000000-0000-4000-8000-000000000001', '{}',
		       'news', 'news:kayitlar-' || n, 1, '{}', 'members', '{}'
		FROM generate_series(1, 2) n`); err != nil {
		t.Fatal(err)
	}
	const insert = `INSERT INTO news_send_approvals (task_id, sent_by, idempotency_key, request_sha256, approved_in, approved_by, self_approved, expected_version, result)
		VALUES ('40000000-0000-4000-8000-00000000000`
	if _, err := database.Pool.Exec(ctx, insert+`1', 'core', 'k1', 'h', 'core', 'a', false, 1, '{}')`); err != nil {
		t.Fatal(err)
	}
	for name, refused := range map[string]string{
		"a second approval":  `1', 'core', 'k2', 'h', 'core', 'a', false, 1, '{}')`,
		"the key again":      `2', 'core', 'k1', 'h', 'core', 'a', false, 1, '{}')`,
		"no send":            `9', 'core', 'k2', 'h', 'core', 'a', false, 1, '{}')`,
		"approved elsewhere": `2', 'core', 'k2', 'h', 'baska', 'a', false, 1, '{}')`,
		"no version":         `2', 'core', 'k2', 'h', 'core', 'a', false, 0, '{}')`,
		"an empty key":       `2', 'core', '', 'h', 'core', 'a', false, 1, '{}')`,
	} {
		if _, err := database.Pool.Exec(ctx, insert+refused); err == nil {
			t.Errorf("accepted: %s", name)
		}
	}
	if _, err := database.Pool.Exec(ctx, insert+`2', 'other', 'k1', 'h', 'core', 'a', false, 1, '{}')`); err != nil {
		t.Errorf("another caller's same key: %v", err)
	}
	if err := runner.Migrate(beforeNewsSendApprovals); err != nil {
		t.Fatalf("down: %v", err)
	}
	var exists bool
	if err := database.Pool.QueryRow(ctx, `SELECT to_regclass('news_send_approvals') IS NOT NULL`).Scan(&exists); err != nil || exists {
		t.Errorf("table after down: %v %v", exists, err)
	}
	if err := runner.Migrate(newsSendApprovals); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
