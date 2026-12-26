package database

import (
	"context"
	"regexp"
	"strings"
	"testing"
)

// Each lane's take, the query as sqlc generated it from query.sql, reads its
// own pending index: a lane's turn never walks the other lane's rows
// (idx_mail_queue_pending_system, idx_mail_queue_pending_bulk). The system
// lane's gives the order it takes rows in (no sort); the bulk lane's all of it
// but the id, which its index does not hold: only the rows due at one instant
// are sorted, never the whole lane (an incremental sort, its keys presorted).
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
	// So is a full sort, as cheap here as an incremental one.
	if _, err := conn.Exec(ctx, `SET enable_seqscan = off; SET enable_sort = off`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = conn.Exec(context.Background(), `RESET enable_seqscan; RESET enable_sort`) }()
	presorted := regexp.MustCompile(`Presorted Key: \S*next_attempt_at, \S*created_at\n`)
	for query, index := range map[string]string{
		processSystemQueueItems: "idx_mail_queue_pending_system",
		processBulkQueueItems:   "idx_mail_queue_pending_bulk",
	} {
		rows, err := conn.Query(ctx, "EXPLAIN "+query, "skynotify-a-1", 3)
		if err != nil {
			t.Fatal(err)
		}
		var plan strings.Builder
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			plan.WriteString(line + "\n")
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		ordered := !strings.Contains(plan.String(), "Sort")
		if query == processBulkQueueItems {
			ordered = presorted.MatchString(plan.String())
		}
		if !strings.Contains(plan.String(), "Index Scan using "+index) || !ordered {
			t.Errorf("the take does not read %s in order:\n%s", index, plan.String())
		}
	}
}
