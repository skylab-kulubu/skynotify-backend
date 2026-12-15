package migrations_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skynotify-backend/internal/migrations"
	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

// The newest migration in db/migrations. Distinct from
// migrations.LegacyBaselineVersion, which is the one older schema a running
// database may be adopted at — the two were the same number until templates
// grew keys, and conflating them hid what each test was actually asserting.
const latestMigrationVersion = uint(20261206200000)

func TestRunAppliesAllMigrationsToFreshDatabase(t *testing.T) {
	database := testpostgres.StartDatabase(t)

	version, err := migrations.Run(context.Background(), database.URL, 0)
	if err != nil {
		t.Fatal(err)
	}
	if version != latestMigrationVersion {
		t.Fatalf("version = %d, want %d", version, latestMigrationVersion)
	}

	var columns int
	if err := database.Pool.QueryRow(context.Background(), `
		SELECT count(*)
		FROM information_schema.columns
		WHERE table_schema = 'public'
		  AND table_name IN ('templates', 'mailing_lists')
		  AND column_name IN ('archived_at', 'archived_by')
	`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if columns != 4 {
		t.Fatalf("archive columns = %d, want 4", columns)
	}

	version, err = migrations.Run(context.Background(), database.URL, 0)
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	if version != latestMigrationVersion {
		t.Fatalf("second version = %d, want %d", version, latestMigrationVersion)
	}
}

// newerImage is a release after this build: it applied a migration this
// build does not embed (expand-contract, so this build still works on it).
func newerImage(t *testing.T, database testpostgres.Database, dirty bool) (newer uint) {
	t.Helper()
	ctx := context.Background()
	if _, err := migrations.Run(ctx, database.URL, 0); err != nil {
		t.Fatal(err)
	}
	newer = latestMigrationVersion + 1
	if _, err := database.Pool.Exec(ctx, `CREATE TABLE newer_image (id int)`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `UPDATE schema_migrations SET version = $1, dirty = $2`, int64(newer), dirty); err != nil {
		t.Fatal(err)
	}
	return newer
}

// The rollback: the image before a release with a migration starts with
// DATABASE_MIGRATIONS_MODE=apply on the schema the release left. It applies
// nothing, leaves the version and says so in a line a machine reads.
func TestRunStartsAnOlderImageOnANewerSchema(t *testing.T) {
	database := testpostgres.StartDatabase(t)
	newer := newerImage(t, database, false)
	var logs bytes.Buffer
	previous := log.Logger
	log.Logger = zerolog.New(&logs)
	t.Cleanup(func() { log.Logger = previous })

	version, err := migrations.Run(context.Background(), database.URL, 0)
	if err != nil || version != newer {
		t.Fatalf("Run = %d %v, want %d", version, err, newer)
	}
	var line map[string]any
	if err := json.Unmarshal(logs.Bytes(), &line); err != nil {
		t.Fatalf("log %q: %v", logs.String(), err)
	}
	message, _ := line[zerolog.MessageFieldName].(string)
	if line[zerolog.LevelFieldName] != "warn" || line["version"] != float64(newer) ||
		line["embedded_version"] != float64(latestMigrationVersion) || !strings.Contains(message, "newer than this build") {
		t.Fatalf("log line %q", logs.String())
	}
	var stored int64
	var dirty bool
	if err := database.Pool.QueryRow(context.Background(), `SELECT version, dirty FROM schema_migrations`).Scan(&stored, &dirty); err != nil ||
		uint(stored) != newer || dirty {
		t.Fatalf("schema_migrations %d dirty=%v %v", stored, dirty, err)
	}
}

// A newer migration that failed (its version left dirty) still stops the
// older image: it needs a person.
func TestRunRefusesAnOlderImageOnADirtyNewerSchema(t *testing.T) {
	database := testpostgres.StartDatabase(t)
	newerImage(t, database, true)
	if _, err := migrations.Run(context.Background(), database.URL, 0); err == nil || !strings.Contains(err.Error(), "dirty") {
		t.Fatalf("err = %v, want the dirty refusal", err)
	}
}

func TestRunRequiresExplicitBaselineForLegacySchema(t *testing.T) {
	database := testpostgres.StartDatabase(t)
	if _, err := database.Pool.Exec(context.Background(), `CREATE TABLE legacy_data (id bigint PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}

	_, err := migrations.Run(context.Background(), database.URL, 0)
	if err == nil {
		t.Fatal("legacy database unexpectedly migrated without a baseline")
	}
	if !strings.Contains(err.Error(), "DATABASE_MIGRATIONS_BASELINE_VERSION") {
		t.Fatalf("error = %q, want actionable baseline instruction", err)
	}
}

func TestRunBaselinesExistingSchemaWithoutReplayingOldMigrations(t *testing.T) {
	database := testpostgres.StartDatabase(t)
	applyLegacySchema(t, database)

	if _, err := database.Pool.Exec(context.Background(), `
		INSERT INTO templates (name, html_content, plain_text_content, react_email_content, subject)
		VALUES ('Korunacak', '<p>İçerik</p>', 'İçerik', '{}', 'Konu')
	`); err != nil {
		t.Fatal(err)
	}

	version, err := migrations.Run(context.Background(), database.URL, migrations.LegacyBaselineVersion)
	if err != nil {
		t.Fatal(err)
	}
	// Adopted at the baseline, then carried forward: the migrations newer than
	// the baseline still run, the ones it already has do not.
	if version != latestMigrationVersion {
		t.Fatalf("version = %d, want %d", version, latestMigrationVersion)
	}

	var templates int
	if err := database.Pool.QueryRow(context.Background(), `SELECT count(*) FROM templates`).Scan(&templates); err != nil {
		t.Fatal(err)
	}
	if templates != 1 {
		t.Fatalf("templates = %d, want preserved row", templates)
	}
}

func TestRunRejectsBaselineWhenLegacySchemaDoesNotMatch(t *testing.T) {
	database := testpostgres.StartDatabase(t)
	if _, err := database.Pool.Exec(context.Background(), `CREATE TABLE legacy_data (id bigint PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}

	_, err := migrations.Run(context.Background(), database.URL, migrations.LegacyBaselineVersion)
	if err == nil {
		t.Fatal("mismatched legacy schema unexpectedly accepted")
	}
	if !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("error = %q, want schema mismatch", err)
	}
}

// applyLegacySchema builds the database as it stood at the verified baseline —
// migrations newer than the baseline are deliberately left out, because the
// point of adopting a legacy database is that those still have to run.
func applyLegacySchema(t *testing.T, database testpostgres.Database) {
	t.Helper()
	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate migration runner test")
	}
	migrationsDir := filepath.Join(filepath.Dir(filename), "..", "..", "db", "migrations")
	files, err := filepath.Glob(filepath.Join(migrationsDir, "*.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(files)
	for _, file := range files {
		version := migrationVersion(t, file)
		if version > migrations.LegacyBaselineVersion {
			continue
		}

		migration, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(context.Background(), string(migration)); err != nil {
			t.Fatalf("apply %s: %v", filepath.Base(file), err)
		}
	}
}

func migrationVersion(t *testing.T, path string) uint {
	t.Helper()
	name := filepath.Base(path)
	digits := strings.SplitN(name, "_", 2)[0]
	version, err := strconv.ParseUint(digits, 10, 64)
	if err != nil {
		t.Fatalf("parse migration version from %s: %v", name, err)
	}
	return uint(version)
}
