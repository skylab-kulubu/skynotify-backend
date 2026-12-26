package database

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Each lane's take, the query as sqlc generated it from query.sql, reads its
// own pending index: a lane's turn never walks the other lane's rows
// (idx_mail_queue_pending_system, idx_mail_queue_pending_bulk). The system
// lane's gives the order it takes rows in (no sort). The bulk lane's gives the
// rows that are due, all of them: the sends give one in turn, so they are
// sorted (TestTheBulkTakeOverManyDueRows says what that costs).
func TestEachLaneTakeReadsItsOwnIndex(t *testing.T) {
	db := lifecycleStore(t)
	ctx := context.Background()
	queueOf(t, db, 200)
	if _, err := db.Conn.Exec(ctx, `UPDATE mail_queue SET priority = 0 WHERE random() < 0.5`); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Conn.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	// Sequential scans off: on a table this small the planner would read it
	// whole; what matters is which index it picks when it uses one.
	if _, err := conn.Exec(ctx, `ANALYZE mail_queue`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `SET enable_seqscan = off; SET enable_sort = off`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = conn.Exec(context.Background(), `RESET enable_seqscan; RESET enable_sort`) }()
	const system, bulk, both = "idx_mail_queue_pending_system", "idx_mail_queue_pending_bulk", "idx_mail_queue_active_jobs"

	plan := explained(t, conn, "EXPLAIN "+processSystemQueueItems, "skynotify-a-1", 3)
	if !strings.Contains(plan, "Index Scan using "+system) || strings.Contains(plan, "Sort") {
		t.Errorf("the system take does not read %s in order:\n%s", system, plan)
	}
	plan = explained(t, conn, "EXPLAIN "+processBulkQueueItems, "skynotify-a-1", time.Time{}, 3)
	if !strings.Contains(plan, bulk) || strings.Contains(plan, system) || strings.Contains(plan, both) {
		t.Errorf("the bulk take does not read %s alone:\n%s", bulk, plan)
	}
}

// explained is the plan EXPLAIN query answers with.
func explained(t *testing.T, conn *pgxpool.Conn, query string, args ...any) string {
	t.Helper()
	rows, err := conn.Query(context.Background(), query, args...)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(lines, "\n")
}

// The bulk take and the gates' look ahead order every due row. Over 50,000
// rows sent, with 2,000 rows of one send due and then 10,000 of twenty, just
// queued (the statistics do not know them) and analyzed: each execution time is
// logged (go test -v). A CI runner's speed varies, so only a limit far above
// them is asserted, and that no plan goes through the due rows again for each
// of them.
func TestTheBulkTakeOverManyDueRows(t *testing.T) {
	db := lifecycleStore(t)
	ctx := context.Background()
	conn, err := db.Conn.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	queue := func(status string, sends, each int) {
		t.Helper()
		exec(`WITH sends AS (
			INSERT INTO mail_tasks (sent_by, body_variables, purpose, category, created_at)
			SELECT 'sub', '{}', 'duyuru', 'club:duyuru', now() - n * interval '1 minute' FROM generate_series(1, $2::int) n
			RETURNING id, created_at)
			INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status, priority, created_at, next_attempt_at)
			SELECT id, 'Üye', 'uye' || n || '@ornek.example.net', 'Konu', repeat(md5(n::text), 30), $1::text::mail_queue_status, 0, created_at, created_at
			FROM sends, generate_series(1, $3::int) n`, status, sends, each)
	}
	queue("sent", 250, 200)
	// Prepared, as the driver runs them: only then has a plan mode a meaning.
	takes := []struct{ name, query, args string }{
		{"take", processBulkQueueItems, "'olcum', '0001-01-01', 1"},
		{"consent_ahead", getConsentGateNextRows, "'0001-01-01', 1000"},
		{"preference_ahead", getPreferenceGateNextRows, "'0001-01-01', 1000"},
	}
	for _, c := range takes {
		exec(`PREPARE ` + c.name + ` AS ` + c.query)
	}
	defer func() { _, _ = conn.Exec(context.Background(), `DEALLOCATE ALL; RESET plan_cache_mode`) }()
	executionTime := regexp.MustCompile(`Execution Time: ([0-9.]+) ms`)
	const most = 2 * time.Second
	for _, due := range []struct {
		sends, each int
		analyzed    bool
	}{{1, 2000, false}, {1, 2000, true}, {20, 500, false}, {20, 500, true}} {
		exec(`DELETE FROM mail_queue WHERE status = 'pending'`)
		exec(`ANALYZE mail_tasks; ANALYZE mail_queue`)
		queue("pending", due.sends, due.each)
		if due.analyzed {
			exec(`ANALYZE mail_tasks; ANALYZE mail_queue`)
		}
		for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
			exec(`SET plan_cache_mode = ` + mode)
			for _, c := range takes {
				exec(`BEGIN`)
				plan := explained(t, conn, "EXPLAIN (ANALYZE, BUFFERS) EXECUTE "+c.name+"("+c.args+")")
				exec(`ROLLBACK`)
				took := executionTime.FindStringSubmatch(plan)
				if took == nil {
					t.Fatalf("no execution time:\n%s", plan)
				}
				t.Logf("PLAN %d sends of %d due, analyzed %t, %s, %s: %s ms", due.sends, due.each, due.analyzed, mode, c.name, took[1])
				if strings.Contains(plan, "Rows Removed by Join Filter") {
					t.Errorf("the %s goes through the due rows for each of them:\n%s", c.name, plan)
				}
				if spent, err := time.ParseDuration(took[1] + "ms"); err != nil || spent > most {
					t.Errorf("the %s took %s ms (%v), want at most %s:\n%s", c.name, took[1], err, most, plan)
				}
			}
		}
	}
}
