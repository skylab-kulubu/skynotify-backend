package migrations_test

import (
	"context"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	dbmigrations "github.com/skylab-kulubu/skynotify-backend/db/migrations"
	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

// wrongVerifyFiles runs fsys's up migrations in order on an empty database
// and says which <version>.verify.sql do not tell whether their migration
// ran: 0 right before it, 1 right after it, and still 1 after the last one.
func wrongVerifyFiles(t *testing.T, fsys fs.FS) (wrong []string) {
	t.Helper()
	ctx := context.Background()
	pool := testpostgres.StartDatabase(t).Pool
	ups, err := fs.Glob(fsys, "*.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	verify, err := fs.Glob(fsys, "*.verify.sql")
	if err != nil {
		t.Fatal(err)
	}
	says := func(file, when string, want int) {
		query, err := fs.ReadFile(fsys, file)
		if err != nil {
			t.Fatal(err)
		}
		var got int
		if err := pool.QueryRow(ctx, string(query)).Scan(&got); err != nil {
			wrong = append(wrong, fmt.Sprintf("%s %s: %v", file, when, err))
		} else if got != want {
			wrong = append(wrong, fmt.Sprintf("%s %s: %d, want %d", file, when, got, want))
		}
	}
	slices.Sort(ups)
	left := slices.Clone(verify)
	for _, up := range ups {
		version, _, _ := strings.Cut(up, "_")
		file := version + ".verify.sql"
		i := slices.Index(left, file)
		if i >= 0 {
			left = slices.Delete(left, i, i+1)
			says(file, "before", 0)
		}
		sql, err := fs.ReadFile(fsys, up)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("%s: %v", up, err)
		}
		if i >= 0 {
			says(file, "after", 1)
		}
	}
	for _, file := range left {
		wrong = append(wrong, file+": no migration")
	}
	for _, file := range verify {
		if !slices.Contains(left, file) {
			says(file, "at the end", 1)
		}
	}
	return wrong
}

func sqlFile(sql string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(sql)} }

func verifyTable(name string) *fstest.MapFile {
	return sqlFile("SELECT CASE WHEN to_regclass('public." + name + "') IS NOT NULL THEN 1 ELSE 0 END;")
}

// The release runs a migration's verify file before and after it. An example
// migration after the real ones keeps the check at work while none of them
// has a file.
func TestVerifyFilesTellTheirMigration(t *testing.T) {
	files := fstest.MapFS{
		"99990101000000_example.up.sql": sqlFile("CREATE TABLE verify_example (id INT);"),
		"99990101000000.verify.sql":     verifyTable("verify_example"),
	}
	names, err := fs.Glob(dbmigrations.Files, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		b, err := fs.ReadFile(dbmigrations.Files, name)
		if err != nil {
			t.Fatal(err)
		}
		files[name] = &fstest.MapFile{Data: b}
	}
	for _, w := range wrongVerifyFiles(t, files) {
		t.Error(w)
	}
}

func TestWrongVerifyFilesAreFound(t *testing.T) {
	got := wrongVerifyFiles(t, fstest.MapFS{
		"1_good.up.sql":   sqlFile("CREATE TABLE good (id INT);"),
		"1.verify.sql":    verifyTable("good"),
		"2_always.up.sql": sqlFile("CREATE TABLE always (id INT);"),
		"2.verify.sql":    sqlFile("SELECT CASE WHEN true THEN 1 ELSE 0 END;"),
		"3_never.up.sql":  sqlFile("CREATE TABLE never (id INT);"),
		"3.verify.sql":    verifyTable("nevr"),
		"4_undone.up.sql": sqlFile("CREATE TABLE undone (id INT);"),
		"4.verify.sql":    verifyTable("undone"),
		"5_undo.up.sql":   sqlFile("DROP TABLE undone;"),
		"6.verify.sql":    verifyTable("good"),
	})
	want := []string{
		"2.verify.sql before: 1, want 0",
		"3.verify.sql after: 0, want 1",
		"6.verify.sql: no migration",
		"3.verify.sql at the end: 0, want 1",
		"4.verify.sql at the end: 0, want 1",
	}
	if !slices.Equal(got, want) {
		t.Errorf("found %q, want %q", got, want)
	}
}
