package testpostgres_test

import (
	"context"
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

// The databases of one server share nothing: what one test writes, or drops
// from the schema, no other sees, and an empty one has no schema.
func TestDatabasesAreSeparate(t *testing.T) {
	ctx := context.Background()
	first, second, empty := testpostgres.StartMigrated(t), testpostgres.StartMigrated(t), testpostgres.StartDatabase(t)
	if _, err := first.Pool.Exec(ctx, `INSERT INTO mailing_lists (name) VALUES ('Üyeler'); DROP TABLE mail_queue CASCADE`); err != nil {
		t.Fatal(err)
	}
	var tables, lists int
	const count = `SELECT count(*) FROM pg_tables WHERE schemaname = 'public'`
	if err := second.Pool.QueryRow(ctx, count+` AND tablename IN ('mail_queue', 'mailing_lists')`).Scan(&tables); err != nil || tables != 2 {
		t.Fatalf("the second database has %d of the two tables: %v", tables, err)
	}
	if err := second.Pool.QueryRow(ctx, `SELECT count(*) FROM mailing_lists`).Scan(&lists); err != nil || lists != 0 {
		t.Fatalf("the second database has %d lists, want none: %v", lists, err)
	}
	if err := empty.Pool.QueryRow(ctx, count).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("the empty database has %d tables: %v", tables, err)
	}
}
