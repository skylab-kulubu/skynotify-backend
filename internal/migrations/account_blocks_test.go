package migrations_test

import (
	"context"
	"crypto/sha256"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/skykit-go/events"
	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

// The migrations of core's events on skynotify.core and the account access
// gate's own record.
const (
	consumedEvents = uint(20261204230000)
	accountBlocks  = uint(20261204230100)
)

// consumed_events is skykit-go's events.Schema column for column (the
// module's store reads and writes it), and the module's store finds a repeat
// in it. account_blocks takes a 32-byte digest once, an erasure or a disabled
// account, from core's event or the Erasure command, and nothing else. Down
// drops both, and up runs again.
func TestConsumedEventsAndAccountBlocks(t *testing.T) {
	database := testpostgres.StartDatabase(t)
	ctx := context.Background()
	runner := migrationRunner(t, database.URL)
	for _, version := range []uint{consumedEvents, accountBlocks} {
		if err := runner.Migrate(version); err != nil {
			t.Fatalf("up to %d: %v", version, err)
		}
	}

	// events.Schema in a schema of its own, to compare with the migration's.
	if _, err := database.Pool.Exec(ctx, `CREATE SCHEMA skykit`); err != nil {
		t.Fatal(err)
	}
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `SET search_path = skykit`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, events.Schema); err != nil {
		t.Fatalf("events.Schema: %v", err)
	}
	if _, err := conn.Exec(ctx, `RESET search_path`); err != nil {
		t.Fatal(err)
	}
	conn.Release()
	shape := func(schema string) string {
		rows, err := database.Pool.Query(ctx, `
			SELECT column_name || ' ' || data_type || ' ' || is_nullable || ' ' || coalesce(column_default, '')
			FROM information_schema.columns WHERE table_schema = $1 AND table_name = 'consumed_events'
			UNION ALL
			SELECT 'index ' || indexname || ' ' || regexp_replace(indexdef, ' ON [a-z]+\.', ' ON ')
			FROM pg_indexes WHERE schemaname = $1 AND tablename = 'consumed_events'
			UNION ALL
			SELECT 'check ' || pg_get_constraintdef(c.oid)
			FROM pg_constraint c JOIN pg_class r ON r.oid = c.conrelid JOIN pg_namespace n ON n.oid = r.relnamespace
			WHERE n.nspname = $1 AND r.relname = 'consumed_events'
			ORDER BY 1`, schema)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(lines, "\n")
	}
	if got, want := shape("public"), shape("skykit"); got != want || got == "" {
		t.Fatalf("consumed_events is not events.Schema:\n%s\nwant\n%s", got, want)
	}

	store := events.NewPostgres(database.Pool)
	for i, want := range []bool{false, true} {
		duplicate, err := store.Consume(ctx, "skynotify.core", "https://api.yildizskylab.com", "e-1", func(pgx.Tx) error { return nil })
		if err != nil || duplicate != want {
			t.Fatalf("consume %d: duplicate %v, %v; want %v", i+1, duplicate, err, want)
		}
	}

	digest := sha256.Sum256([]byte("5f7c2a8e-0000-4000-8000-000000000001"))
	for _, row := range []struct {
		digest         []byte
		reason, source string
		ok             bool
	}{
		{digest[:], "erasure", "core_event", true},
		{digest[:], "erasure", "erasure_command", false}, // the same person twice
		{digest[:31], "erasure", "core_event", false},
		{[]byte("5f7c2a8e-0000-4000-8000-00000000"), "nonsense", "core_event", false},
		{[]byte("5f7c2a8e-0000-4000-8000-00000001"), "disabled", "core_event", true},
		{[]byte("5f7c2a8e-0000-4000-8000-00000002"), "erasure", "erasure_command", true},
		{[]byte("5f7c2a8e-0000-4000-8000-00000003"), "erasure", "redis", false},
	} {
		_, err := database.Pool.Exec(ctx, `INSERT INTO account_blocks (sub_digest, reason, source, blocked_at) VALUES ($1, $2, $3, now())`,
			row.digest, row.reason, row.source)
		if (err == nil) != row.ok {
			t.Errorf("%d bytes, %s from %s: written %v, want %v (%v)", len(row.digest), row.reason, row.source, err == nil, row.ok, err)
		}
	}

	if err := runner.Migrate(manualRetry); err != nil {
		t.Fatalf("down: %v", err)
	}
	var tables int
	if err := database.Pool.QueryRow(ctx, `
		SELECT count(*) FROM information_schema.tables
		WHERE table_schema = 'public' AND table_name IN ('consumed_events', 'account_blocks')`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 0 {
		t.Fatalf("down left %d of the tables", tables)
	}
	if err := runner.Migrate(accountBlocks); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
