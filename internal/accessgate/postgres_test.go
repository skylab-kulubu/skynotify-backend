package accessgate_test

import (
	"context"
	"testing"
	"time"

	"github.com/skylab-kulubu/skynotify-backend/internal/accessgate"
	"github.com/skylab-kulubu/skynotify-backend/internal/migrations"
	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

// The own record on Postgres: a block is kept by digest, the first erasure
// row stays, a disabled row becomes an erasure, a disabled account is
// blocked but not being erased, and the gate on it answers allowed,
// blocked, and unavailable once the database is gone.
func TestOwnRecord(t *testing.T) {
	ctx := context.Background()
	database := testpostgres.StartDatabase(t)
	if _, err := migrations.Run(ctx, database.URL, 0); err != nil {
		t.Fatal(err)
	}
	store := accessgate.NewStore(database.Pool)
	gate := accessgate.NewPostgresGate(store)
	other := "5f7c2a8e-0000-4000-8000-000000000002"
	disabled := "5f7c2a8e-0000-4000-8000-000000000003"
	first := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

	if d := gate.Check(ctx, person); d != accessgate.Allowed {
		t.Fatalf("before: %s", d)
	}
	if err := accessgate.BlockErasure(ctx, database.Pool, person, accessgate.SourceCoreEvent, first); err != nil {
		t.Fatal(err)
	}
	if err := accessgate.BlockErasure(ctx, database.Pool, person, accessgate.SourceErasureCommand, first.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `INSERT INTO account_blocks (sub_digest, reason, source, blocked_at) VALUES ($1, 'disabled', 'core_event', $2)`,
		accessgate.Digest(disabled), first); err != nil {
		t.Fatal(err)
	}
	for sub, want := range map[string]accessgate.Decision{person: accessgate.Blocked, other: accessgate.Allowed, disabled: accessgate.Blocked} {
		if d := gate.Check(ctx, sub); d != want {
			t.Errorf("%s: %s, want %s", sub, d, want)
		}
	}
	if erasing, err := store.ErasureRecorded(ctx, disabled); err != nil || erasing {
		t.Fatalf("a disabled account is being erased: %v %v", erasing, err)
	}
	if err := accessgate.BlockErasure(ctx, database.Pool, disabled, accessgate.SourceErasureCommand, first.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if erasing, err := store.ErasureRecorded(ctx, disabled); err != nil || !erasing {
		t.Fatalf("the erasure did not override the disabled row: %v %v", erasing, err)
	}

	var source string
	var at time.Time
	if err := database.Pool.QueryRow(ctx, `SELECT source, blocked_at FROM account_blocks WHERE sub_digest = $1`, accessgate.Digest(person)).Scan(&source, &at); err != nil {
		t.Fatal(err)
	}
	if source != accessgate.SourceCoreEvent || !at.Equal(first) {
		t.Fatalf("the first block was not kept: %s %s", source, at)
	}
	var subjects int
	if err := database.Pool.QueryRow(ctx, `SELECT count(*) FROM account_blocks WHERE position($1::bytea IN sub_digest) > 0`, []byte(person)).Scan(&subjects); err != nil || subjects != 0 {
		t.Fatalf("a row holds the subject itself: %d %v", subjects, err)
	}

	database.Pool.Close()
	if d := gate.Check(ctx, person); d != accessgate.Unavailable {
		t.Fatalf("database gone: %s", d)
	}
	if err := accessgate.BlockErasure(ctx, database.Pool, person, accessgate.SourceCoreEvent, first); err == nil {
		t.Fatal("a block without the database")
	}
}
