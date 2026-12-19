package mailer

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

// The mandatory mail of a deletion (erase_after_send) is never held back, even
// where the send knows whose address it is; nor is a recipient known by
// address alone looked up. Neither reads the record: the database here has no
// connection.
func TestDeletionNoticesAreNeverHeldBack(t *testing.T) {
	sub := uuid.New()
	rows := []commonMailRow{
		{RecipientEmail: "silinen@example.com", RecipientSub: &sub, EraseAfterSend: true},
		{RecipientEmail: "dis@example.com"},
	}
	q := &queue{q: database.New(nil)}
	kept, err := q.withoutErased(context.Background(), rows)
	if err != nil || len(kept) != 2 {
		t.Fatalf("kept %d of 2 rows, %v", len(kept), err)
	}
}
