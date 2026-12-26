package database

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"
)

// A News record goes to a mailbox once (idx_mail_queue_news_once). Erased
// people's rows all have the same empty address, so each gives the record up:
// everyone it went to can be erased, and the send keeps its counts.
func TestEraseAccountOfEveryoneANewsRecordWentTo(t *testing.T) {
	const (
		task      = "4a000000-0000-4000-8000-000000000001"
		record    = "news:bahar-senligi"
		zeynepSub = "d1e2f3a4-b5c6-4d7e-8f90-a1b2c3d4e5f6"
	)
	ctx := context.Background()
	deniz := eraseDeniz(uuid.Nil)
	ayse := AccountErasure{Subject: otherSub, Emails: []string{"ayse@example.com"}}

	for _, test := range []struct {
		name string
		// Rows of the record besides Zeynep's, who stays.
		rows  string
		erase []AccountErasure
		sent  int
	}{
		{
			name: "two people, one after the other",
			rows: `($1, 'Deniz Yılmaz', '` + erasedSchool + `', '` + erasedSub + `', 's', 'b', 'sent', now(), $2),
			       ($1, 'Ayşe Kaya', 'ayse@example.com', '` + otherSub + `', 's', 'b', 'sent', now(), $2)`,
			erase: []AccountErasure{deniz, ayse},
			sent:  3,
		},
		{
			name: "one person, at two addresses",
			rows: `($1, 'Deniz Yılmaz', '` + erasedSchool + `', '` + erasedSub + `', 's', 'b', 'sent', now(), $2),
			       ($1, 'Deniz Yılmaz', 'Deniz@Example.com', '` + erasedSub + `', 's', 'b', 'failed', NULL, $2)`,
			erase: []AccountErasure{deniz},
			sent:  2,
		},
		{
			name: "after someone erased while the row kept the record",
			rows: `($1, 'Silinmiş kullanıcı', '', NULL, '', '', 'sent', now(), $2),
			       ($1, 'Deniz Yılmaz', '` + erasedSchool + `', '` + erasedSub + `', 's', 'b', 'sent', now(), $2)`,
			erase: []AccountErasure{deniz},
			sent:  3,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := erasureStore(t)
			if _, err := store.Conn.Exec(ctx, `
				INSERT INTO mail_tasks (id, sent_by, template_id, body_variables, source_kind, source_ref, source_version, source_snapshot, source_audience)
				VALUES ($1, $2, '10000000-0000-4000-8000-000000000001', '{}', 'news', $3, 1, '{}', 'members')`, task, approverSub, record); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Conn.Exec(ctx, `
				INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, recipient_sub, subject, body, status, sent_at, source_ref) VALUES
				($1, 'Zeynep Ak', 'zeynep@example.com', '`+zeynepSub+`', 's', 'b', 'sent', now(), $2),
				`+test.rows, task, record); err != nil {
				t.Fatal(err)
			}
			rows := queryCount(t, store, `SELECT count(*) FROM mail_queue WHERE task_id = $1`, task)

			for _, person := range test.erase {
				person.RequestID = uuid.New()
				receipt, err := store.EraseAccount(ctx, person)
				if err != nil {
					t.Fatalf("erase %s: %v", person.Subject, err)
				}
				if receipt == nil {
					t.Fatalf("erase %s: no receipt", person.Subject)
				}
				if n := queryCount(t, store, `SELECT count(*) FROM mail_queue WHERE task_id = $1 AND recipient_sub = $2::uuid`, task, person.Subject); n != 0 {
					t.Errorf("%d rows of the send still name %s", n, person.Subject)
				}
			}

			// The send's own numbers are read by task_id: they stay.
			if n := queryCount(t, store, `SELECT count(*) FROM mail_queue WHERE task_id = $1`, task); n != rows {
				t.Errorf("rows of the send = %d, want %d", n, rows)
			}
			if n := queryCount(t, store, `SELECT count(*) FROM mail_queue WHERE task_id = $1 AND status = 'sent'`, task); n != test.sent {
				t.Errorf("sent rows of the send = %d, want %d", n, test.sent)
			}
			// Who is not erased has had the record; nobody erased is asked for.
			addresses, err := store.ListNewsSourceAddresses(ctx, ListNewsSourceAddressesParams{SourceRef: record, MaybeSentPrefix: "send failed:", RetryWindowDays: 7})
			if err != nil || !slices.Contains(addresses, "zeynep@example.com") || slices.Contains(addresses, erasedSchool) {
				t.Errorf("addresses the record went to = %v, %v", addresses, err)
			}
			people, err := store.ListNewsSourcePeople(ctx, ListNewsSourcePeopleParams{SourceRef: record})
			if err != nil || len(people) != 1 || !slices.Contains(people, uuid.MustParse(zeynepSub)) {
				t.Errorf("people the record went to = %v, %v", people, err)
			}
		})
	}
}
