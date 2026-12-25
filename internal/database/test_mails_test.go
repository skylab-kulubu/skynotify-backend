package database

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// Account erasure replaces the person in the record of their test mails and
// leaves another's as it was.
func TestEraseAccountReplacesWhoSentATestMail(t *testing.T) {
	store := erasureStore(t)
	ctx := context.Background()
	for sub, name := range map[string]string{erasedSub: "Deniz Yılmaz", otherSub: "Ayşe Kaya"} {
		if err := store.RecordTestMail(ctx, RecordTestMailParams{
			Kind: "send", TemplateID: uuid.New(), Recipients: 2, ActorSub: sub, ActorName: &name,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.EraseAccount(ctx, eraseDeniz(uuid.New())); err != nil {
		t.Fatal(err)
	}
	for _, want := range [][2]string{{DeletedUserSubject, DeletedUserName}, {otherSub, "Ayşe Kaya"}} {
		if n := queryCount(t, store, `SELECT count(*) FROM mail_test_sends WHERE actor_sub = $1 AND actor_name = $2`, want[0], want[1]); n != 1 {
			t.Errorf("test mails of %s: %d, want 1", want[1], n)
		}
	}
}

// The content sweep's turn deletes the records older than their retention, a
// batch at a time, and leaves the newer ones.
func TestOldTestMailRecordsAreDeleted(t *testing.T) {
	store := lifecycleStore(t)
	ctx := context.Background()
	if _, err := store.Conn.Exec(ctx, `
		INSERT INTO mail_test_sends (kind, template_id, recipients, queued, actor_sub, created_at)
		SELECT 'send', gen_random_uuid(), 1, 0, 'gonderen', now() - interval '800 days' FROM generate_series(1, 5);
		INSERT INTO mail_test_sends (kind, template_id, recipients, queued, actor_sub, created_at)
		VALUES ('news', gen_random_uuid(), 1, 0, 'gonderen', now() - interval '10 days');`); err != nil {
		t.Fatal(err)
	}
	deleted, err := store.DeleteTestMails(ctx, 730, 2)
	if err != nil {
		t.Fatal(err)
	}
	if left := queryCount(t, store, `SELECT count(*) FROM mail_test_sends`); deleted != 5 || left != 1 {
		t.Errorf("deleted %d, left %d; want the five past 730 days gone and the recent one kept", deleted, left)
	}
}
