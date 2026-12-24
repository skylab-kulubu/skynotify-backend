package database

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// Account erasure deletes the person's own drafts, takes them out of everyone
// else's, empties the variables of one that names them or was to them alone, and
// leaves the other drafts as they were. A draft it changed has a new revision, so
// a tab that has it open does not write the person back unseen.
func TestEraseAccountTakesThePersonOutOfTheSendDrafts(t *testing.T) {
	store := erasureStore(t)
	ctx := context.Background()
	const ayse = `{"email": "ayse@example.com", "full_name": "Ayşe Kaya"}`
	deniz := `{"email": "` + erasedPersonal + `", "full_name": "Deniz Yılmaz"}`
	draft := func(owner, people, variables string) uuid.UUID {
		id := uuid.New()
		if _, err := store.Conn.Exec(ctx, `INSERT INTO mail_task_drafts (id, owner_sub, recipients, body_variables, updated_at)
			VALUES ($1, $2, $3, $4, now() - interval '3 days')`, id, owner, people, variables); err != nil {
			t.Fatal(err)
		}
		return id
	}
	own := draft(erasedSub, `[`+ayse+`]`, `{"Subject": "Benim"}`)
	both := draft(otherSub, `[`+deniz+`, `+ayse+`]`, `{"Subject": "Merhaba"}`)
	alone := draft(otherSub, `[`+deniz+`]`, `{"Code": "123"}`)
	naming := draft(otherSub, `[`+ayse+`]`, `{"BodyHtml": "Konuğumuz deniz yılmaz"}`)
	others := draft(otherSub, `[`+ayse+`]`, `{"Subject": "Bizim"}`)
	saying := draft(otherSub, `[]`, `{"Subject": "Bizim"}`)
	for id, inbox := range map[uuid.UUID]string{
		both:   `{"title": "Merhaba"}`,
		alone:  `{"title": "Merhaba"}`,
		saying: `{"title": "Söyleşi", "summary": "Konuğumuz Deniz Yılmaz"}`,
		others: `{"title": "Bizim"}`,
	} {
		if _, err := store.Conn.Exec(ctx, `UPDATE mail_task_drafts SET channels = '{email,inbox}', inbox = $2 WHERE id = $1`, id, inbox); err != nil {
			t.Fatal(err)
		}
	}
	for owner, key := range map[string]string{erasedSub: "a", otherSub: "b"} {
		if err := store.RecordMailTaskDraftSend(ctx, RecordMailTaskDraftSendParams{DraftID: uuid.New(), OwnerSub: owner, IdempotencyKey: key, Result: []byte(`[]`)}); err != nil {
			t.Fatal(err)
		}
	}

	receipt, err := store.EraseAccount(ctx, eraseDeniz(uuid.New()))
	if err != nil {
		t.Fatal(err)
	}
	if counts := receiptCounts(t, receipt); counts[AccountErasureSendDraftsDeleted] != 1 || counts[AccountErasureSendDraftRecipientsRemoved] != 2 {
		t.Errorf("counts = %v, want 1 draft deleted and the person taken out of 2", counts)
	}
	if n := queryCount(t, store, `SELECT count(*) FROM mail_task_drafts WHERE id = $1`, own); n != 0 {
		t.Error("the person's own draft is still there")
	}
	for name, want := range map[string]struct {
		id                uuid.UUID
		people, variables string
		inbox             string
		revision          int
	}{
		"to them and another":      {both, `[` + ayse + `]`, `{"Subject": "Merhaba"}`, `{"title": "Merhaba"}`, 2},
		"to them alone":            {alone, `[]`, `{}`, ``, 2},
		"naming them":              {naming, `[` + ayse + `]`, `{}`, ``, 2},
		"naming them in the inbox": {saying, `[]`, `{"Subject": "Bizim"}`, ``, 2},
		"about someone else":       {others, `[` + ayse + `]`, `{"Subject": "Bizim"}`, `{"title": "Bizim"}`, 1},
	} {
		var people, variables, inbox string
		var revision int
		var touched bool
		if err := store.Conn.QueryRow(ctx, `SELECT recipients::text, body_variables::text, COALESCE(inbox::text, ''), revision, updated_at > now() - interval '1 day'
			FROM mail_task_drafts WHERE id = $1`, want.id).Scan(&people, &variables, &inbox, &revision, &touched); err != nil {
			t.Fatal(err)
		}
		if people != want.people || variables != want.variables || inbox != want.inbox || revision != want.revision || touched {
			t.Errorf("%s: %s %s %s at %d (kept longer: %v), want %s %s %s at %d", name, people, variables, inbox, revision, touched, want.people, want.variables, want.inbox, want.revision)
		}
	}
	if left := queryString(t, store, `SELECT string_agg(idempotency_key, ',') FROM mail_task_draft_sends`); left == nil || *left != "b" {
		t.Errorf("records of sent drafts left: %v, want the other person's", left)
	}
}

// The content sweep's turn deletes the drafts nobody has written for 30 days and
// the records of the ones sent 72 hours ago, a batch at a time.
func TestOldSendDraftsAreDeleted(t *testing.T) {
	store := lifecycleStore(t)
	ctx := context.Background()
	if _, err := store.Conn.Exec(ctx, `
		INSERT INTO mail_task_drafts (id, owner_sub, created_at, updated_at)
		SELECT gen_random_uuid(), 'yazan', now() - interval '90 days', now() - interval '30 days 1 hour' FROM generate_series(1, 5);
		INSERT INTO mail_task_drafts (id, owner_sub, created_at, updated_at)
		VALUES (gen_random_uuid(), 'yazan', now() - interval '90 days', now() - interval '29 days');
		INSERT INTO mail_task_draft_sends (draft_id, owner_sub, idempotency_key, result, created_at)
		VALUES (gen_random_uuid(), 'yazan', 'eski', '[]', now() - interval '73 hours'), (gen_random_uuid(), 'yazan', 'yeni', '[]', now() - interval '71 hours');`); err != nil {
		t.Fatal(err)
	}
	deleted, err := store.DeleteSendDrafts(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if left := queryCount(t, store, `SELECT count(*) FROM mail_task_drafts`); deleted != 5 || left != 1 {
		t.Errorf("deleted %d, left %d; want the five nobody wrote for 30 days gone and the other kept", deleted, left)
	}
	if left := queryString(t, store, `SELECT string_agg(idempotency_key, ',') FROM mail_task_draft_sends`); left == nil || *left != "yeni" {
		t.Errorf("records of sent drafts left: %v, want the recent one", left)
	}
}
