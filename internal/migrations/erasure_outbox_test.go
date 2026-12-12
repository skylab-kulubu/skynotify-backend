package migrations_test

import (
	"strings"
	"testing"

	"github.com/skylab-kulubu/skykit-go/events/outbox"
	migrations "github.com/skylab-kulubu/skynotify-backend/db/migrations"
	"github.com/skylab-kulubu/skynotify-backend/internal/coreevents"
)

func TestErasureOutboxSchema(t *testing.T) {
	box, err := outbox.New(coreevents.ReplyTable)
	if err != nil {
		t.Fatal(err)
	}
	sql, err := migrations.Files.ReadFile("20261212220000_skynotify_event_outbox.up.sql")
	if err != nil || !strings.Contains(string(sql), box.Schema()) {
		t.Fatal("migration does not match skykit-go's outbox")
	}
}
