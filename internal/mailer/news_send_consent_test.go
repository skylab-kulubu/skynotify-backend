package mailer_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
)

// A News send (POST /v1/news_sends) mails accounts (recipient_sub set), and
// members of the current membership year who have none yet at the address of
// their record. The latter is asked of core again as the mail goes out,
// whatever SKYNOTIFY_LIST_CONSENT says: an address that is no member's any more
// (the record was cancelled, the year is over), or that is now an account's
// that turned the announcements off, gets it only with its own consent.
func TestANewsSendReachesAnAddressWithoutAnAccountOnlyByTheYear(t *testing.T) {
	for name, gate := range map[string]mailer.ConsentGate{"list consent off": {}, "list consent on": {ListConsent: true}} {
		t.Run(name, func(t *testing.T) {
			logs := captureMailerLogs(t)
			db := suppressionQueue(t)
			core := yearCore()
			gate.Core = core
			m := gatedMailer(t, db, gate, purposesOn())
			mailer.PrepareTurns(m, 30)

			purpose, category, absent := mailer.PurposeDuyuru, "club:haber", true
			ref := "news:kulup-toplantisi"
			member := uuid.New()
			// Names start with an ASCII letter: initialTemplate writes the name's first byte.
			task, err := m.EnqueueWithRecipients(context.Background(), mailer.EnqueueWithRecipientsParams{
				SentBy: laneSender, TemplateID: initialTemplate, BodyVariables: []byte(`{}`), SourceRef: &ref,
				Purpose: mailer.SendPurpose{Purpose: &purpose, Category: &category, CommercialContentAbsent: &absent},
				Recipients: []mailer.RecipientInfo{
					{FullName: "Uye", Email: "misafir@example.com", Sub: &member},
					{FullName: "Elif", Email: "Elif@example.com"},
					{FullName: "Zeynep", Email: "zeynep@example.com"},
					{FullName: "Iptal", Email: "eski@example.com"},
					{FullName: "Can", Email: "can@example.com"},
					{FullName: "Rizali", Email: "rizali@example.com"},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			expectGate(t, db, task, takenTo(gatedTurn(t, m)),
				[]string{"misafir@example.com", "Elif@example.com", "zeynep@example.com", "rizali@example.com"},
				[]string{"eski@example.com", "can@example.com"})
			for _, call := range core.calls() {
				if strings.Contains(call, "misafir@example.com") {
					t.Errorf("core was asked about the member's row, which names its account: %q", call)
				}
			}
			for _, line := range logs.lines(t) {
				if said := fmt.Sprint(line); strings.Contains(said, "@example.com") {
					t.Errorf("the log names an address: %s", said)
				}
			}
		})
	}
}
