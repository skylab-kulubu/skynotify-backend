package mailer_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/consent"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
)

// A News send (POST /v1/news_sends) mails accounts (recipient_sub set), and
// members of the current membership year who have none yet at the address of
// their record. The latter is asked of core again as the mail goes out,
// whatever SKYNOTIFY_LIST_CONSENT says: an address that is no member's any more
// (the record was cancelled, the year is over) gets it only with its own
// consent.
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

// Who opened an account at the address while the mail waited, and turned its
// category off, does not get it: not by the fee, nor by a consent they gave
// before. Core is asked in the send's own category, so another one turned off
// holds nothing back; and a consent alone does not send it while core has not
// said whose the address is.
func TestANewsMailInTheQueueObeysTheAccountOpenedSince(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	core := yearCore()
	core.resolveDown = true
	m := gatedMailer(t, db, mailer.ConsentGate{Core: core}, purposesOn())
	mailer.PrepareTurns(m, 30)
	// Core is asked again at once after it failed.
	mailer.SetConsentTiming(m, time.Minute, 2*time.Second, 0, 0, nil)
	purpose, category, absent, ref := mailer.PurposeDuyuru, "club:haber", true, "news:kulup-toplantisi"
	task, err := m.EnqueueWithRecipients(context.Background(), mailer.EnqueueWithRecipientsParams{
		SentBy: laneSender, TemplateID: initialTemplate, BodyVariables: []byte(`{}`), SourceRef: &ref,
		Purpose: mailer.SendPurpose{Purpose: &purpose, Category: &category, CommercialContentAbsent: &absent},
		Recipients: []mailer.RecipientInfo{
			{FullName: "Elif", Email: "Elif@example.com"},
			{FullName: "Zeynep", Email: "zeynep@example.com"},
			{FullName: "Rizali", Email: "rizali@example.com"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	if taken := gatedTurn(t, m); len(taken) != 0 {
		t.Fatalf("%d went before core said whose the addresses are", len(taken))
	}
	mailer.WaitConsentFetches(m)
	core.mu.Lock()
	core.resolveDown = false
	core.accounts["elif@example.com"], core.accounts["rizali@example.com"] = true, true
	core.refused = map[string]string{"club:haber elif@example.com": consent.ReasonOptedOut, "club:haber rizali@example.com": consent.ReasonOptedOut,
		"club:duyuru zeynep@example.com": consent.ReasonOptedOut}
	core.mu.Unlock()
	if taken := takenTo(gatedTurn(t, m)); len(taken) != 1 || taken["zeynep@example.com"].ID == uuid.Nil {
		t.Errorf("taken %d, want Zeynep's alone, who turned another category off", len(taken))
	}
	for _, email := range []string{"Elif@example.com", "rizali@example.com"} {
		if got := rowTo(t, db, task, email); got.status != "failed" || got.error != "preference: opted_out" || got.attempts != 0 {
			t.Errorf("%s: %+v, want failed with preference: opted_out", email, got)
		}
	}
}
