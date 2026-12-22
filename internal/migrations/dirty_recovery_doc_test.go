package migrations_test

import (
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	dbmigrations "github.com/skylab-kulubu/skynotify-backend/db/migrations"
)

var (
	sqlComment      = regexp.MustCompile(`--[^\n]*`)
	concurrentIndex = regexp.MustCompile(`(?i)\bINDEX\s+CONCURRENTLY\s+(?:IF\s+(?:NOT\s+)?EXISTS\s+)?(\w+)`)
)

// A CONCURRENTLY migration that fails can leave an INVALID index behind, so
// docs/database-migrations.md (Kirli sürüm) says for each of them which index
// to look at and which version to go back to; its query asks after them all.
func TestTheDirtyVersionGuideNamesEveryConcurrentIndex(t *testing.T) {
	t.Parallel()
	guide, err := os.ReadFile("../../docs/database-migrations.md")
	if err != nil {
		t.Fatal(err)
	}
	names, err := fs.Glob(dbmigrations.Files, "*.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(names)
	found, previous := 0, ""
	for _, name := range names {
		version, _, _ := strings.Cut(name, "_")
		sql, err := fs.ReadFile(dbmigrations.Files, name)
		if err != nil {
			t.Fatal(err)
		}
		if index := concurrentIndex.FindSubmatch(sqlComment.ReplaceAll(sql, nil)); index != nil {
			found++
			if row := "| `" + version + "` | `" + string(index[1]) + "` | `" + previous + "` |"; !strings.Contains(string(guide), row) {
				t.Errorf("the guide's table lacks %s", row)
			}
			if !strings.Contains(string(guide), "'"+string(index[1])+"'") {
				t.Errorf("the guide's query does not ask after %s", index[1])
			}
		}
		previous = version
	}
	if found == 0 {
		t.Fatal("no CONCURRENTLY migration found: the test tests nothing")
	}
}
