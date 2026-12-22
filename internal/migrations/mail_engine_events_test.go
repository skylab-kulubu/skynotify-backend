package migrations_test

import (
	"context"
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

// The migrations of the sender engine's events and of the paused sends' index.
const (
	mailEngineEvents = uint(20261222220000)
	mailTasksPaused  = uint(20261222220100)
)

// Up makes a table that takes the four kinds and no other, and the index; down
// drops both and leaves the sends; up runs again.
func TestMailEngineEvents(t *testing.T) {
	database := testpostgres.StartDatabase(t)
	ctx := context.Background()
	runner := migrationRunner(t, database.URL)
	if err := runner.Migrate(mailEngineEvents); err != nil {
		t.Fatalf("migrate to %d: %v", mailEngineEvents, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO mail_tasks (sent_by, body_variables, paused_at, paused_reason) VALUES ('sub', '{}', now(), 'operator');
		INSERT INTO mail_engine_events (kind) VALUES ('throttle'), ('failure_pause'), ('retry_requested'), ('uncertain')`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `INSERT INTO mail_engine_events (kind) VALUES ('nonsense')`); err == nil {
		t.Error("an event of an unknown kind was written")
	}
	if err := runner.Migrate(mailTasksPaused); err != nil {
		t.Fatalf("up: %v", err)
	}
	var valid bool
	if err := database.Pool.QueryRow(ctx,
		`SELECT indisvalid FROM pg_index WHERE indexrelid = 'idx_mail_tasks_paused'::regclass`).Scan(&valid); err != nil || !valid {
		t.Fatalf("the paused sends' index: valid %v, %v", valid, err)
	}

	if err := runner.Steps(-2); err != nil {
		t.Fatalf("down: %v", err)
	}
	var gone bool
	var sends int
	if err := database.Pool.QueryRow(ctx, `
		SELECT to_regclass('mail_engine_events') IS NULL AND to_regclass('idx_mail_tasks_paused') IS NULL,
		       (SELECT count(*) FROM mail_tasks WHERE paused_at IS NOT NULL)`).Scan(&gone, &sends); err != nil {
		t.Fatal(err)
	}
	if !gone || sends != 1 {
		t.Errorf("after down: table and index gone %v, %d paused sends; want true and 1", gone, sends)
	}
	if err := runner.Migrate(mailTasksPaused); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
