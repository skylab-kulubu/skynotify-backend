package migrations_test

import (
	"context"
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

// The migration that names tracked links (hub ticket
// skynotify-frontend-rewrite 22).
const nameMailTaskLinks = uint(20261206200000)

// Up leaves a row from before with no label, source or role; takes two rows
// of one address (two buttons); refuses a label without an address, a label
// on a personal or none source, an unknown source or role, and a label past
// 200 characters. Down drops the columns and leaves UNIQUE (task_id, url)
// out: the rows of one address the image after wrote stay, and the queries
// of the image from before — the reports' links, the redirect, the mailer's
// targets — read them. Up runs again.
func TestNameMailTaskLinks(t *testing.T) {
	database := testpostgres.StartDatabase(t)
	ctx := context.Background()
	runner := migrationRunner(t, database.URL)
	if err := runner.Migrate(accountBlocks); err != nil {
		t.Fatalf("migrate to %d: %v", accountBlocks, err)
	}
	const task = "73000000-0000-4000-8000-000000000001"
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO mail_tasks (id, sent_by, body_variables) VALUES ('`+task+`', 'sub', '{}');
		INSERT INTO mail_task_links (task_id, link_token, url, position)
		VALUES ('`+task+`', decode('0000000000000001', 'hex'), 'https://skylab.example/haber', 0);`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO mail_task_links (task_id, link_token, url, position)
		VALUES ('`+task+`', decode('0000000000000002', 'hex'), 'https://skylab.example/haber', 1)`); err == nil {
		t.Fatal("before: a second row of one address was taken")
	}

	if err := runner.Migrate(nameMailTaskLinks); err != nil {
		t.Fatalf("up: %v", err)
	}
	var named int
	if err := database.Pool.QueryRow(ctx, `
		SELECT count(*) FROM mail_task_links WHERE label IS NULL AND label_source IS NULL AND role IS NULL`).Scan(&named); err != nil || named != 1 {
		t.Fatalf("a row from before: %d unnamed (%v), want 1", named, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO mail_task_links (task_id, link_token, url, position, label, label_source, role)
		VALUES ('`+task+`', decode('0000000000000002', 'hex'), 'https://skylab.example/haber', 1, 'Kapak', 'alt', 'content'),
		       ('`+task+`', decode('0000000000000003', 'hex'), 'https://skylab.example/kayit', 2, NULL, 'personal', 'content'),
		       ('`+task+`', decode('0000000000000004', 'hex'), 'https://skylab.example/web', 3, 'Tarayıcıda gör', 'text', 'system')`); err != nil {
		t.Fatalf("two buttons to one address, a personal and a system link: %v", err)
	}
	for _, bad := range []struct{ name, sql string }{
		{"label without its address", `INSERT INTO mail_task_links (task_id, link_token, url, url_cleared_reason, position, label, label_source)
			VALUES ('` + task + `', decode('0000000000000005', 'hex'), NULL, 'expired', 4, 'Etiket', 'text')`},
		{"label on a personal source", `INSERT INTO mail_task_links (task_id, link_token, url, position, label, label_source)
			VALUES ('` + task + `', decode('0000000000000005', 'hex'), 'https://skylab.example/a', 4, 'Ayşe', 'personal')`},
		{"label on none", `INSERT INTO mail_task_links (task_id, link_token, url, position, label, label_source)
			VALUES ('` + task + `', decode('0000000000000005', 'hex'), 'https://skylab.example/a', 4, 'x', 'none')`},
		{"unknown source", `INSERT INTO mail_task_links (task_id, link_token, url, position, label_source)
			VALUES ('` + task + `', decode('0000000000000005', 'hex'), 'https://skylab.example/a', 4, 'guess')`},
		{"unknown role", `INSERT INTO mail_task_links (task_id, link_token, url, position, role)
			VALUES ('` + task + `', decode('0000000000000005', 'hex'), 'https://skylab.example/a', 4, 'theme')`},
		{"label past 200", `INSERT INTO mail_task_links (task_id, link_token, url, position, label, label_source)
			VALUES ('` + task + `', decode('0000000000000005', 'hex'), 'https://skylab.example/a', 4, repeat('a', 201), 'text')`},
		{"empty label", `INSERT INTO mail_task_links (task_id, link_token, url, position, label, label_source)
			VALUES ('` + task + `', decode('0000000000000005', 'hex'), 'https://skylab.example/a', 4, '', 'text')`},
		{"two links at one position", `INSERT INTO mail_task_links (task_id, link_token, url, position)
			VALUES ('` + task + `', decode('0000000000000005', 'hex'), 'https://skylab.example/a', 0)`},
	} {
		if _, err := database.Pool.Exec(ctx, bad.sql); err == nil {
			t.Errorf("%s was taken", bad.name)
		}
	}
	// Emptying the address and the label together, the role kept.
	if _, err := database.Pool.Exec(ctx, `
		UPDATE mail_task_links SET url = NULL, label = NULL, url_cleared_reason = 'expired' WHERE link_token = decode('0000000000000002', 'hex')`); err != nil {
		t.Fatalf("emptying a named link: %v", err)
	}

	if err := runner.Migrate(accountBlocks); err != nil {
		t.Fatalf("down: %v", err)
	}
	var columns int
	if err := database.Pool.QueryRow(ctx, `
		SELECT count(*) FROM information_schema.columns
		WHERE table_name = 'mail_task_links' AND column_name IN ('label', 'label_source', 'role')`).Scan(&columns); err != nil || columns != 0 {
		t.Fatalf("down left %d columns (%v)", columns, err)
	}
	// The image from before with two rows of one address: its queries, as
	// they were (query.sql before 20261206200000).
	if _, err := database.Pool.Exec(ctx, `
		UPDATE mail_task_links SET url = 'https://skylab.example/haber', url_cleared_reason = NULL WHERE link_token = decode('0000000000000002', 'hex')`); err != nil {
		t.Fatal(err)
	}
	var reports int
	if err := database.Pool.QueryRow(ctx, `SELECT count(*) FROM (SELECT id, position, url, url_cleared_reason FROM mail_task_links
		WHERE task_id = $1 ORDER BY position) l WHERE url = 'https://skylab.example/haber'`, task).Scan(&reports); err != nil || reports != 2 {
		t.Errorf("ListTrackingLinks before: %d rows of the address (%v), want 2", reports, err)
	}
	for _, token := range []string{"0000000000000001", "0000000000000002"} {
		var url string
		if err := database.Pool.QueryRow(ctx, `SELECT url FROM mail_task_links WHERE link_token = decode($1, 'hex')`, token).Scan(&url); err != nil ||
			url != "https://skylab.example/haber" {
			t.Errorf("ResolveTrackingLink before, token %s: %q (%v)", token, url, err)
		}
	}
	var targets int
	if err := database.Pool.QueryRow(ctx, `SELECT count(*) FROM (SELECT link_token, url::text AS url FROM mail_task_links
		WHERE task_id = $1 AND url IS NOT NULL ORDER BY position) l`, task).Scan(&targets); err != nil || targets != 4 {
		t.Errorf("ListMailTaskLinkTargets before: %d (%v), want 4", targets, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO mail_task_links (task_id, link_token, url, position)
		VALUES ('`+task+`', decode('0000000000000006', 'hex'), 'https://skylab.example/haber', 5)`); err != nil {
		t.Errorf("down: the image from before cannot write a link: %v", err)
	}

	if err := runner.Migrate(nameMailTaskLinks); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
