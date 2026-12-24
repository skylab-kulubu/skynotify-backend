package migrations_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

// The migration that keeps the drafts of the sends, and the one before it.
const (
	testMails      = uint(20261223150000)
	mailTaskDrafts = uint(20261223170000)
)

// A draft goes to a list or to people, never both; one record per sent draft and
// per key of a person's. Down drops both tables.
func TestMailTaskDraftsMigrationGoesUpAndDown(t *testing.T) {
	database := testpostgres.StartDatabase(t)
	ctx := context.Background()
	runner := migrationRunner(t, database.URL)
	if err := runner.Migrate(testMails); err != nil {
		t.Fatalf("migrate to %d: %v", testMails, err)
	}
	if err := runner.Migrate(mailTaskDrafts); err != nil {
		t.Fatalf("up: %v", err)
	}
	const id = `'0b6f2a3e-8d1c-4f5e-9a7b-3c2d1e0f9a8b'`
	for _, step := range []struct{ statement, want string }{
		{`INSERT INTO mail_task_drafts (id, owner_sub) VALUES (` + id + `, 'yazan')`, ""},
		{`INSERT INTO mail_task_drafts (id, owner_sub) VALUES (` + id + `, 'baska')`, "23505"},
		{`UPDATE mail_task_drafts SET mail_list_id = gen_random_uuid()`, ""},
		{`UPDATE mail_task_drafts SET recipients = '[{"email": "ayse@example.com"}]'`, "23514"},
		{`UPDATE mail_task_drafts SET recipients = '{}', mail_list_id = NULL`, "23514"},
		{`INSERT INTO mail_task_draft_sends (draft_id, owner_sub, idempotency_key, result) VALUES (` + id + `, 'yazan', 'k', '[]')`, ""},
		{`INSERT INTO mail_task_draft_sends (draft_id, owner_sub, idempotency_key, result) VALUES (gen_random_uuid(), 'yazan', 'k', '[]')`, "23505"},
		{`INSERT INTO mail_task_draft_sends (draft_id, owner_sub, idempotency_key, result) VALUES (gen_random_uuid(), 'baska', 'k', '[]')`, ""},
	} {
		_, err := database.Pool.Exec(ctx, step.statement)
		code := ""
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			code = pgErr.Code
		}
		if code != step.want || (err != nil) != (step.want != "") {
			t.Errorf("%s: err = %v, want SQLSTATE %q", step.statement, err, step.want)
		}
	}

	if err := runner.Migrate(testMails); err != nil {
		t.Fatalf("down: %v", err)
	}
	var left int
	if err := database.Pool.QueryRow(ctx, `SELECT count(*) FROM pg_class WHERE relname IN ('mail_task_drafts', 'mail_task_draft_sends')`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("down left %d of the two tables", left)
	}
}
