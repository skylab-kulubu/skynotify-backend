package migrations_test

import (
	"context"
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

// The migration after them lets a draft keep a send's channels.
const draftChannels = uint(20261223180300)

const (
	beforeSendInbox  = uint(20261223170000)
	sendInbox        = uint(20261223180000)
	sendInboxOnce    = uint(20261223180200)
	sendInboxPerson  = "1a000000-0000-4000-8000-000000000001"
	sendInboxTask    = "40000000-0000-4000-8000-0000000000f1"
	sendInboxMessage = "80000000-0000-4000-8000-0000000000f1"
)

// Up leaves the sends and the items there are as they were, lets a send's
// items beside a notification's, one a person each, and refuses an item of
// both or of neither; the image of before goes on writing. Down deletes the
// sends' items, and the image of before reads and writes the inbox again.
func TestSendInboxChannel(t *testing.T) {
	database := testpostgres.StartDatabase(t)
	ctx := context.Background()
	runner := migrationRunner(t, database.URL)
	if err := runner.Migrate(beforeSendInbox); err != nil {
		t.Fatalf("migrate to %d: %v", beforeSendInbox, err)
	}
	exec := func(query string) error {
		_, err := database.Pool.Exec(ctx, query)
		return err
	}
	must := func(query string) {
		t.Helper()
		if err := exec(query); err != nil {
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
	// What the image of before writes to the inbox, and how it keeps one item
	// a person.
	const oldItem = `
		INSERT INTO inbox_items (user_id, notification_id, notification_type, title, expires_at)
		VALUES ('` + sendInboxPerson + `', '` + sendInboxMessage + `', 'team.joined', 'Ekibe katıldın', now() + interval '1 day')
		ON CONFLICT (notification_id, user_id) DO NOTHING`
	must(`INSERT INTO notification_types (key, default_channels) VALUES ('team.joined', '{inbox}')`)
	must(`INSERT INTO notifications (id, type, sent_by, idempotency_key, request_sha256) VALUES ('` + sendInboxMessage + `', 'team.joined', 'core', 'k1', 'x')`)
	must(oldItem)
	must(`INSERT INTO mail_tasks (sent_by, body_variables, created_at) VALUES ('old', '{}', now() - interval '1 hour')`)

	if err := runner.Migrate(sendInboxOnce); err != nil {
		t.Fatalf("up: %v", err)
	}
	must(oldItem)
	must(`INSERT INTO mail_tasks (sent_by, body_variables) VALUES ('old', '{}')`)
	if n := count(`SELECT count(*) FROM mail_tasks WHERE channels = '{email}' AND inbox IS NULL AND inbox_counts IS NULL`); n != 2 {
		t.Errorf("%d of the 2 sends of before go by mail alone", n)
	}
	if n := count(`SELECT count(*) FROM pg_constraint WHERE conname IN ('mail_tasks_channels', 'inbox_items_task_id_fkey', 'inbox_items_one_source') AND convalidated`); n != 3 {
		t.Errorf("%d of the 3 constraints are validated", n)
	}
	if n := count(`SELECT count(*) FROM pg_index WHERE indexrelid = 'idx_inbox_items_once_per_send'::regclass AND indisvalid AND indisunique`); n != 1 {
		t.Error("the index of one item a person a send is not valid")
	}

	must(`INSERT INTO mail_tasks (id, sent_by, body_variables, channels, created_at) VALUES ('` + sendInboxTask + `', 'x', '{}', '{inbox}', now() - interval '1 hour')`)
	status := func() (status string) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `SELECT mail_task_status('`+sendInboxTask+`')`).Scan(&status); err != nil {
			t.Fatal(err)
		}
		return status
	}
	if got := status(); got != "failed" {
		t.Errorf("a send that wrote nothing reads %s", got)
	}
	must(`UPDATE mail_tasks SET inbox_counts = '{"written": 1}' WHERE id = '` + sendInboxTask + `'`)
	if got := status(); got != "sent" {
		t.Errorf("a send that wrote an item and no mail reads %s", got)
	}
	must(`INSERT INTO inbox_items (user_id, task_id, notification_type, title, expires_at) VALUES ('` + sendInboxPerson + `', '` + sendInboxTask + `', 'operator.send', 'x', now())`)
	for name, query := range map[string]string{
		"a second item of one send for one person": `INSERT INTO inbox_items (user_id, task_id, notification_type, title, expires_at) VALUES ('` + sendInboxPerson + `', '` + sendInboxTask + `', 'operator.send', 'x', now())`,
		"an item of neither":                       `INSERT INTO inbox_items (user_id, notification_type, title, expires_at) VALUES ('` + sendInboxPerson + `', 'x', 'x', now())`,
		"an item of both":                          `INSERT INTO inbox_items (user_id, task_id, notification_id, notification_type, title, expires_at) VALUES (gen_random_uuid(), '` + sendInboxTask + `', '` + sendInboxMessage + `', 'x', 'x', now())`,
		"an item of no send there is":              `INSERT INTO inbox_items (user_id, task_id, notification_type, title, expires_at) VALUES ('` + sendInboxPerson + `', gen_random_uuid(), 'x', 'x', now())`,
		"an unknown channel":                       `INSERT INTO mail_tasks (sent_by, body_variables, channels) VALUES ('x', '{}', '{sms}')`,
		"no channel":                               `INSERT INTO mail_tasks (sent_by, body_variables, channels) VALUES ('x', '{}', '{}')`,
	} {
		if err := exec(query); err == nil {
			t.Errorf("accepted: %s", name)
		}
	}

	if err := runner.Migrate(beforeSendInbox); err != nil {
		t.Fatalf("down: %v", err)
	}
	if n := count(`SELECT count(*) FROM inbox_items WHERE notification_id IS NOT NULL`); n != 1 || count(`SELECT count(*) FROM inbox_items`) != 1 {
		t.Errorf("after down %d items of notifications are there, want the 1 and no other", n)
	}
	must(oldItem)
	if err := exec(`INSERT INTO inbox_items (user_id, notification_type, title, expires_at) VALUES ('` + sendInboxPerson + `', 'x', 'x', now())`); err == nil {
		t.Error("after down an item may name no notification")
	}
	if n := count(`SELECT count(*) FROM information_schema.columns WHERE (table_name, column_name) IN (('inbox_items', 'task_id'), ('mail_tasks', 'channels'), ('mail_tasks', 'inbox'), ('mail_tasks', 'inbox_counts'))`); n != 0 {
		t.Errorf("after down %d columns are left", n)
	}
	if got := status(); got != "failed" {
		t.Errorf("after down a send to the inbox alone reads %s", got)
	}
	if err := runner.Migrate(sendInboxOnce); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if sendInbox >= sendInboxOnce {
		t.Error("the index comes before its column")
	}
}

// A draft of before says nothing of where it goes, and the image of before goes
// on writing drafts. Down deletes the draft that was to go to the inbox alone:
// without its column it would go out as mail.
func TestMailTaskDraftChannels(t *testing.T) {
	database := testpostgres.StartDatabase(t)
	ctx := context.Background()
	runner := migrationRunner(t, database.URL)
	must := func(query string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	if err := runner.Migrate(sendInboxOnce); err != nil {
		t.Fatalf("migrate to %d: %v", sendInboxOnce, err)
	}
	const oldDraft = `INSERT INTO mail_task_drafts (id, owner_sub) VALUES (gen_random_uuid(), 'eski')`
	must(oldDraft)
	if err := runner.Migrate(draftChannels); err != nil {
		t.Fatalf("up: %v", err)
	}
	must(oldDraft)
	var silent int
	if err := database.Pool.QueryRow(ctx, `SELECT count(*) FROM mail_task_drafts WHERE channels IS NULL AND inbox IS NULL`).Scan(&silent); err != nil {
		t.Fatal(err)
	}
	if silent != 2 {
		t.Errorf("%d of the 2 drafts of before say nothing of their channels", silent)
	}
	must(`INSERT INTO mail_task_drafts (id, owner_sub, channels, inbox) VALUES
		(gen_random_uuid(), 'kutu', '{inbox}', '{"title": "x"}'), (gen_random_uuid(), 'ikisi', '{inbox,email}', '{"title": "x"}')`)
	if err := runner.Migrate(sendInboxOnce); err != nil {
		t.Fatalf("down: %v", err)
	}
	var left string
	if err := database.Pool.QueryRow(ctx, `SELECT string_agg(owner_sub, ',' ORDER BY owner_sub) FROM mail_task_drafts`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != "eski,eski,ikisi" {
		t.Errorf("after down the drafts are %s, want all but the one to the inbox alone", left)
	}
}
