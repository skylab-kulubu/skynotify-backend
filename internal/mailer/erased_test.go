package mailer_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/accessgate"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
)

// Keycloak lists a person in their Groups until the last step of their
// erasure. A send to the Group writes nothing of theirs meanwhile: no row to
// send, and no failed one with their name and address either.
func TestASendToAGroupWritesNothingOfAnErasedPerson(t *testing.T) {
	db := initialQueue(t)
	ctx := context.Background()
	m := mailer.NewMailer(db, startFakeSMTP(t).config(), mailer.SenderOn)
	ayse, nameless, off, mehmet := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	for _, sub := range []uuid.UUID{ayse, nameless} {
		if err := accessgate.BlockErasure(ctx, db.Conn, sub.String(), accessgate.SourceCoreEvent, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	// A disabled account is not an erased one: its mail is as before.
	if _, err := db.Conn.Exec(ctx, `INSERT INTO account_blocks (sub_digest, reason, source, blocked_at) VALUES ($1, 'disabled', 'core_event', now())`,
		accessgate.Digest(off.String())); err != nil {
		t.Fatal(err)
	}
	send := func(recipients ...mailer.RecipientInfo) uuid.UUID {
		t.Helper()
		task, err := m.EnqueueWithRecipients(ctx, mailer.EnqueueWithRecipientsParams{
			SentBy: laneSender, TemplateID: initialTemplate, BodyVariables: []byte(`{}`), Recipients: recipients,
		})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}

	// Without a name the template does not render: a failed row, were the
	// person not erased.
	rows := rowsOf(t, db, send(
		mailer.RecipientInfo{FullName: "Ayşe Kaya", Email: "ayse@example.com", Sub: &ayse},
		mailer.RecipientInfo{Email: "adsiz@example.com", Sub: &nameless},
		mailer.RecipientInfo{FullName: "Kapalı", Email: "off@example.com", Sub: &off},
		mailer.RecipientInfo{FullName: "Mehmet", Email: "mehmet@example.com", Sub: &mehmet},
		mailer.RecipientInfo{FullName: "Dış", Email: "dis@example.com"},
	))
	if len(rows) != 3 || rows["off@example.com"].status != "pending" || rows["mehmet@example.com"].status != "pending" || rows["dis@example.com"].status != "pending" {
		t.Fatalf("rows %+v", rows)
	}
	if rows := rowsOf(t, db, send(mailer.RecipientInfo{FullName: "Ayşe Kaya", Email: "ayse@example.com", Sub: &ayse})); len(rows) != 0 {
		t.Fatalf("a send to the erased person alone wrote %+v", rows)
	}
	var left int
	if err := db.Conn.QueryRow(ctx, `SELECT count(*) FROM mail_queue WHERE recipient_sub = ANY ($1) OR recipient_email IN ('ayse@example.com', 'adsiz@example.com')`,
		[]uuid.UUID{ayse, nameless}).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d rows name an erased person, %v", left, err)
	}

	// core's mail that the account was deleted goes out all the same, and
	// keeps no record of its own.
	notice, err := m.EnqueueSingle(ctx, database.CreateSingleMailTaskParams{
		SentBy: laneSender, TemplateID: &initialTemplate, BodyVariables: []byte(`{}`),
		RecipientFullName: "Ayşe Kaya", RecipientEmail: "ayse@example.com", EraseAfterSend: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rows := rowsOf(t, db, notice); len(rows) != 1 || rows["ayse@example.com"].status != "pending" {
		t.Fatalf("the deletion notice: %+v", rows)
	}
}
