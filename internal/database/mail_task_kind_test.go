package database

import (
	"context"
	"testing"
)

// mail_task_kind() repeats mail_task_bulk()'s rule for speed. Over every mix
// of what the two read, it says what it would by asking mail_task_bulk(): a
// rule changed in one of them alone fails here.
func TestMailTaskKindFollowsMailTaskBulk(t *testing.T) {
	db := lifecycleStore(t)
	ctx := context.Background()
	tx, err := db.Conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, sql := range []string{
		// The lists, sources, approvals and notifications named are not there.
		`SET LOCAL session_replication_role = replica`,
		`CREATE TABLE test_kinds AS
		 SELECT gen_random_uuid() AS id, *
		 FROM (VALUES ('none'), ('list'), ('form')) AS a (audience),
		      (VALUES (false), (true)) AS n (news),
		      (VALUES (false), (true)) AS p (approved),
		      (VALUES (false), (true)) AS c (notification),
		      (VALUES (NULL), (false), (true)) AS s (by_service),
		      (VALUES (false), (true)) AS e (erased),
		      (VALUES (NULL), (0), (1)) AS q (priority)`,
		`INSERT INTO mail_tasks (id, sent_by, body_variables, mail_list_id, form_source_id, source_kind, source_ref, source_version,
		                         source_snapshot, source_audience, notification_id, sent_by_service, erase_after_send)
		 SELECT id, 'sub', '{}', CASE WHEN audience = 'list' THEN gen_random_uuid() END,
		        CASE WHEN audience = 'form' THEN gen_random_uuid() END, CASE WHEN news THEN 'news' END,
		        CASE WHEN news THEN 'news:' || id END, CASE WHEN news THEN 1 END, CASE WHEN news THEN '{}'::jsonb END,
		        CASE WHEN news THEN 'members' END, CASE WHEN notification THEN gen_random_uuid() END, by_service, erased
		 FROM test_kinds`,
		`INSERT INTO mail_approval_tasks (approval_id, position, task_id)
		 SELECT gen_random_uuid(), 1, id FROM test_kinds WHERE approved`,
		`INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status, priority)
		 SELECT id, 'A', 'a@ornek.example.net', '', '', 'sent', priority FROM test_kinds WHERE priority IS NOT NULL`,
	} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	var sends, kinds, wrong int
	if err := tx.QueryRow(ctx, `
		SELECT count(*), count(DISTINCT kind), count(*) FILTER (WHERE kind IS DISTINCT FROM want)
		FROM (SELECT mail_task_kind(k.id) AS kind,
		             CASE WHEN mail_task_bulk(k.id) OR k.news THEN 'bulk'
		                  WHEN k.notification OR COALESCE(k.by_service, k.erased OR COALESCE(k.priority, 0) > 0) THEN 'system'
		                  ELSE 'single' END AS want
		      FROM test_kinds k
		      OFFSET 0) s`).Scan(&sends, &kinds, &wrong); err != nil {
		t.Fatal(err)
	}
	if sends != 432 || kinds != 3 || wrong != 0 {
		t.Errorf("%d sends of %d kinds, %d of them not the kind mail_task_bulk() makes them; want 432, 3, 0", sends, kinds, wrong)
	}
}

// The functions asked of every send call none of the other mail_task_
// functions: PostgreSQL would plan the inner one again on every call, which
// takes seconds over the sends there are.
func TestFunctionsAskedOfEverySendCallNoOther(t *testing.T) {
	db := lifecycleStore(t)
	for _, function := range []string{"mail_task_kind(uuid)", "mail_task_list_status(uuid)", "mail_task_status(uuid)"} {
		if calls := queryString(t, db, `SELECT substring(prosrc FROM 'mail_task_[a-z_]+\s*\(') FROM pg_proc WHERE oid = $1::regprocedure`, function); calls != nil {
			t.Errorf("%s calls %s", function, *calls)
		}
	}
}
