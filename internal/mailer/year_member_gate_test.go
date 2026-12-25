package mailer_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/consent"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
)

// yearCore knows Berk (a team's, did not pay), Zeynep (paid, in no team), Can
// (an account alone) and Elif (paid, has no account yet); nobody consented but
// rizali@, a guest.
func yearCore() *fakeConsents {
	core := announcementCore()
	core.audiences[consent.PurposeEventInvitations] = []consent.Item{
		{Email: "rizali@example.com", TextVersion: "davet-v2", WithdrawURL: "https://api.example.org/v1/consents/withdraw?token=r"}}
	core.accounts = map[string]bool{"berk@example.com": true, "zeynep@example.com": true, "can@example.com": true}
	core.members = map[string]bool{"berk@example.com": true}
	core.yearMembers = map[string]bool{"zeynep@example.com": true, "elif@example.com": true}
	return core
}

func yearRespondents() []mailer.RecipientInfo {
	return []mailer.RecipientInfo{
		{FullName: "Berk", Email: "berk@example.com"},
		{FullName: "Zeynep", Email: "zeynep@example.com"},
		{FullName: "Elif", Email: "Elif@example.com"},
		{FullName: "Can", Email: "can@example.com"},
		{FullName: "Yabanci", Email: "yabanci@example.com"},
		{FullName: "Rizali", Email: "rizali@example.com"},
	}
}

// expectGate checks which of the send's recipients went and that the others
// were held for want of the consent.
func expectGate(t *testing.T, db *database.Store, task uuid.UUID, taken map[string]database.MailQueue, went, held []string) {
	t.Helper()
	if len(taken) != len(went) {
		t.Errorf("taken %d, want %d", len(taken), len(went))
	}
	for _, email := range went {
		if taken[email].ID == uuid.Nil {
			t.Errorf("%s: %+v, want it sent", email, rowTo(t, db, task, email))
		}
	}
	for _, email := range held {
		if got := rowTo(t, db, task, email); got.status != "failed" || got.error != "suppressed: no_announcement_consent" || got.attempts != 0 {
			t.Errorf("%s: %+v, want failed with suppressed: no_announcement_consent", email, got)
		}
	}
}

// A form's announcement goes without a consent to who is in a team or paid
// the year's fee, an account or not; an account alone does not get it.
func TestAFormsAnnouncementGoesToTheYearsMembers(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	m := gatedMailer(t, db, mailer.ConsentGate{ListConsent: true, Core: yearCore()}, purposesOn())
	task := enqueueToForm(t, db, m, initialTemplate, duyuruSend(true), yearRespondents()...)
	expectGate(t, db, task, takenTo(gatedTurn(t, m)),
		[]string{"berk@example.com", "zeynep@example.com", "Elif@example.com", "rizali@example.com"},
		[]string{"can@example.com", "yabanci@example.com"})
}

// A core that says nothing of the year exempts nobody by it, and no mail
// waits for the word: the team's member goes and the rest need the consent.
func TestACoreThatSaysNothingOfTheYearExemptsNobodyByIt(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	core := yearCore()
	core.yearMembers = nil
	m := gatedMailer(t, db, mailer.ConsentGate{Core: core}, purposesOn())
	task := enqueueToForm(t, db, m, initialTemplate, duyuruSend(true), yearRespondents()...)
	expectGate(t, db, task, takenTo(gatedTurn(t, m)),
		[]string{"berk@example.com", "rizali@example.com"},
		[]string{"zeynep@example.com", "Elif@example.com", "can@example.com", "yabanci@example.com"})
}

// Who turned the announcements off gets none, paid or not, with an account or
// without: SkyNotify's own unsubscribe record holds the mail before the
// consent is asked about.
func TestAYearMemberWhoTurnedAnnouncementsOffGetsNone(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	if _, err := db.Conn.Exec(context.Background(), `
		INSERT INTO mail_unsubscribes (address, stream, source) VALUES
			('zeynep@example.com', 'duyuru', 'link'), ('elif@example.com', 'duyuru', 'link')`); err != nil {
		t.Fatal(err)
	}
	m := gatedMailer(t, db, mailer.ConsentGate{Core: yearCore()}, purposesOn())
	task := enqueueToForm(t, db, m, initialTemplate, duyuruSend(true), yearRespondents()[1:3]...)
	if taken := gatedTurn(t, m); len(taken) != 0 {
		t.Errorf("taken %d, want none", len(taken))
	}
	for _, email := range []string{"zeynep@example.com", "Elif@example.com"} {
		if got := rowTo(t, db, task, email); got.status != "failed" || got.error != "suppressed: unsubscribed" {
			t.Errorf("%s: %+v, want failed with suppressed: unsubscribed", email, got)
		}
	}
}

// The year lifts the consent of a form's announcement alone. A promotional
// mail needs its own consent, a form's too; a duyuru to people or to a list
// goes to an address without an account only with the announcement consent.
func TestTheYearLiftsNoOtherConsent(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	m := gatedMailer(t, db, mailer.ConsentGate{Promotional: true, ListConsent: true, Core: yearCore()}, purposesOn())
	mailer.PrepareTurns(m, 30)
	paid := yearRespondents()[1:3]
	promotional := enqueueToForm(t, db, m, initialTemplate, duyuruSend(false), paid...)
	people := enqueuePurposed(t, m, duyuruSend(true), paid...)
	sent := map[uuid.UUID][]string{}
	for _, row := range gatedTurn(t, m) {
		sent[row.TaskID] = append(sent[row.TaskID], row.RecipientEmail)
	}
	if len(sent[promotional]) != 0 {
		t.Errorf("a promotional mail went to %v, who did not consent to it", sent[promotional])
	}
	for _, email := range []string{"zeynep@example.com", "Elif@example.com"} {
		if got := rowTo(t, db, promotional, email); got.error != "suppressed: no_promotional_consent" {
			t.Errorf("promotional to %s: %+v", email, got)
		}
	}
	if len(sent[people]) != 1 || sent[people][0] != "zeynep@example.com" {
		t.Errorf("the duyuru to people went to %v, want the account's address alone", sent[people])
	}
	if got := rowTo(t, db, people, "Elif@example.com"); got.error != "suppressed: no_announcement_consent" {
		t.Errorf("the duyuru to people, the address without an account: %+v", got)
	}
}
