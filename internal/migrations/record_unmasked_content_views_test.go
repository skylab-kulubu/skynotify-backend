package migrations_test

import (
	"context"
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

const recordUnmaskedContentViews = uint(20261202150000)

// Up lets a record of who opened a sensitive mail say it was opened as sent
// (masked_by none); the records of masked mail stay as they are. Down refuses
// none again for what is written next, and keeps the records that say it.
func TestRecordUnmaskedContentViewsMigrationGoesUpAndDown(t *testing.T) {
	database := testpostgres.StartDatabase(t)
	ctx := context.Background()
	runner := migrationRunner(t, database.URL)
	if err := runner.Migrate(renameToSkyNotify); err != nil {
		t.Fatalf("migrate to %d: %v", renameToSkyNotify, err)
	}
	var task string
	if err := database.Pool.QueryRow(ctx, `
		INSERT INTO mail_tasks (sent_by, body_variables) VALUES ('core', '{}') RETURNING id`).Scan(&task); err != nil {
		t.Fatal(err)
	}
	insert := func(maskedBy string) error {
		_, err := database.Pool.Exec(ctx, `
			INSERT INTO sent_content_views (task_id, queue_item_id, actor_sub, actor_name, masked_by)
			VALUES ($1, gen_random_uuid(), 'sub', 'Ad', $2)`, task, maskedBy)
		return err
	}
	if err := insert("variables"); err != nil {
		t.Fatal(err)
	}
	if insert("none") == nil {
		t.Fatal("none was written before the migration")
	}

	if err := runner.Migrate(recordUnmaskedContentViews); err != nil {
		t.Fatalf("up: %v", err)
	}
	for _, maskedBy := range []string{"none", "variables", "patterns"} {
		if err := insert(maskedBy); err != nil {
			t.Errorf("%s after up: %v", maskedBy, err)
		}
	}
	if insert("raw") == nil {
		t.Error("a masked_by outside the three was written")
	}

	if err := runner.Migrate(renameToSkyNotify); err != nil {
		t.Fatalf("down: %v", err)
	}
	if insert("none") == nil {
		t.Error("none was written after down")
	}
	if err := insert("patterns"); err != nil {
		t.Errorf("patterns after down: %v", err)
	}
	var none, all int
	if err := database.Pool.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE masked_by = 'none'), count(*) FROM sent_content_views`).Scan(&none, &all); err != nil {
		t.Fatal(err)
	}
	if none != 1 || all != 5 {
		t.Errorf("after down: %d records of none, %d in all; want 1 and 5", none, all)
	}
}
