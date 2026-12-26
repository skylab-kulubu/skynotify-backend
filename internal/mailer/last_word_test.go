package mailer_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/tracking"
)

var (
	lastWordElif  = uuid.MustParse("7d3c1f6e-0000-4000-8000-00000000c3c3")
	lastWordDeniz = uuid.MustParse("7d3c1f6e-0000-4000-8000-00000000d4d4")
)

// lastWordQueue is a queue where every address left the duyuru stream two
// hours ago, and core, which knows their people: Ayşe turned the category on
// herself an hour later, Elif an hour before it, Deniz never, and Barış turned
// it off.
func lastWordQueue(t *testing.T) (*database.Store, *fakeVerdicts, mailer.Transactional) {
	t.Helper()
	db := suppressionQueue(t)
	if _, err := db.Conn.Exec(context.Background(), `
		INSERT INTO mail_unsubscribes (address, stream, source, created_at)
		SELECT unnest(ARRAY ['uye@example.com', 'elif@example.com', 'deniz@example.com', 'baris@example.com', 'misafir@example.com', 'mehmet@example.com']),
		       'duyuru', 'link', now() - interval '2 hours'`); err != nil {
		t.Fatal(err)
	}
	core := preferenceCore()
	core.accounts = map[string]string{"uye@example.com": ayseSub.String(), "elif@example.com": lastWordElif.String(),
		"deniz@example.com": lastWordDeniz.String(), "baris@example.com": barisSub.String(), "mehmet@example.com": ayseSub.String()}
	core.turnedOn = map[string]time.Time{ayseSub.String(): time.Now().Add(-time.Hour), lastWordElif.String(): time.Now().Add(-3 * time.Hour)}
	m := mailer.NewMailer(db, startFakeSMTP(t).config(), mailer.SenderOn,
		mailer.WithSendLanes(mailer.SendLanes{Purpose: true}),
		mailer.WithPreferenceGate(mailer.PreferenceGate{On: true, Core: core, Links: skynotifyLinks(t)}),
		operatorTracking(tracking.ModeOff, coreSays(), &fakeAccounts{accounts: map[string]uuid.UUID{
			"uye@example.com": ayseSub, "deniz@example.com": lastWordDeniz, "baris@example.com": barisSub}}))
	mailer.PrepareTurns(m, 20)
	mailer.SetPreferenceTiming(m, time.Minute, 2*time.Second, 30*time.Second, 0, nil)
	return db, core, m
}

func duyuruTo(email string, tracked bool) database.CreateSingleMailTaskParams {
	arg, purpose := singleTo(initialTemplate, email, "Uye", `{"code":"123456"}`), duyuruSend(true)
	arg.TrackingRequested = tracked
	arg.Purpose, arg.Category, arg.CommercialContentAbsent = purpose.Purpose, purpose.Category, purpose.CommercialContentAbsent
	return arg
}

func expectHeld(t *testing.T, db *database.Store, what string, task uuid.UUID, email, want string) {
	t.Helper()
	if got := rowTo(t, db, task, email); got.status != "failed" || got.error != want || got.attempts != 0 {
		t.Errorf("%s to %s: %+v, want failed with %s and nothing tried", what, email, got, want)
	}
}

// Whoever turned the category on themselves after their address left the stream
// gets every duyuru send of it, however they are named: an internal list, a
// Forms source's respondents or a group's members, and one person. Everybody
// else stays out: turned on before that, never, turned off since, or no
// account; and a bounce holds as ever.
func TestThePersonsLastWordHoldsForEveryDuyuruSend(t *testing.T) {
	captureMailerLogs(t)
	db, core, m := lastWordQueue(t)
	ctx := context.Background()

	list := uuid.New()
	if _, err := db.Conn.Exec(ctx, `INSERT INTO mailing_lists (id, name) VALUES ($1, 'Çalıştay')`, list); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Conn.Exec(ctx, `
		WITH people AS (INSERT INTO recipients (full_name, email)
		                SELECT 'Kişi', unnest(ARRAY ['Uye@example.com', 'deniz@example.com', 'misafir@example.com']) RETURNING id)
		INSERT INTO mailing_list_recipients (mail_list_id, recipient_id) SELECT $1, id FROM people`, list); err != nil {
		t.Fatal(err)
	}
	purpose, template := duyuruSend(true), initialTemplate
	toList, err := m.Enqueue(ctx, database.CreateMailTaskParams{SentBy: laneSender, TemplateID: &template, MailListID: &list,
		BodyVariables: []byte(`{"code":"123456"}`), Purpose: purpose.Purpose, Category: purpose.Category, CommercialContentAbsent: purpose.CommercialContentAbsent})
	if err != nil {
		t.Fatal(err)
	}
	toPeople := enqueuePurposed(t, m, purpose,
		mailer.RecipientInfo{FullName: "Uye", Email: "uye@example.com"},
		mailer.RecipientInfo{FullName: "Elif", Email: "elif@example.com"},
		mailer.RecipientInfo{FullName: "Deniz", Email: "deniz@example.com", Sub: &lastWordDeniz},
		mailer.RecipientInfo{FullName: "Barış", Email: "baris@example.com", Sub: &barisSub},
		mailer.RecipientInfo{FullName: "Misafir", Email: "misafir@example.com"},
		mailer.RecipientInfo{FullName: "Mehmet", Email: "mehmet@example.com"},
	)
	toGroup := enqueuePurposed(t, m, purpose, mailer.RecipientInfo{FullName: "Ayşe", Email: "uye@example.com", Sub: &ayseSub})
	single := map[string]uuid.UUID{}
	for name, tracked := range map[string]bool{"one person": false, "one person, tracked": true} {
		if single[name], err = m.EnqueueTrackedSingle(ctx, duyuruTo("uye@example.com", tracked), nil); err != nil {
			t.Fatal(err)
		}
	}
	for what, task := range map[string]uuid.UUID{"the list": toList, "the people": toPeople, "the group": toGroup, "one person": single["one person"], "one person, tracked": single["one person, tracked"]} {
		if got := rowTo(t, db, task, "uye@example.com"); got.status != "pending" {
			t.Errorf("%s to who turned it on since: %+v, want pending", what, got)
		}
	}
	out := "suppressed: unsubscribed"
	expectHeld(t, db, "the list", toList, "deniz@example.com", out)
	expectHeld(t, db, "the list", toList, "misafir@example.com", out)
	for _, email := range []string{"elif@example.com", "deniz@example.com", "baris@example.com", "misafir@example.com"} {
		expectHeld(t, db, "the people", toPeople, email, out)
	}
	expectHeld(t, db, "the people", toPeople, "mehmet@example.com", "suppressed: dsn 5.1.10")
	never, err := m.EnqueueTrackedSingle(ctx, duyuruTo("deniz@example.com", false), nil)
	if err != nil {
		t.Fatal(err)
	}
	expectHeld(t, db, "one person", never, "deniz@example.com", out)

	// The dispatcher lets them pass: the record is older than their rows.
	if taken := preferenceTurn(t, m); len(taken) != 5 {
		t.Errorf("taken %d, want the five to who turned it on", len(taken))
	}

	// Leaving again after it is the last word, for what waits and what comes.
	waiting := enqueuePurposed(t, m, purpose, mailer.RecipientInfo{FullName: "Uye", Email: "uye@example.com"})
	if err := db.Unsubscribe(ctx, "uye@example.com", "duyuru"); err != nil {
		t.Fatal(err)
	}
	if taken := preferenceTurn(t, m); len(taken) != 0 {
		t.Errorf("taken %d after leaving again", len(taken))
	}
	expectHeld(t, db, "what waited", waiting, "uye@example.com", out)
	expectHeld(t, db, "what comes", enqueuePurposed(t, m, purpose, mailer.RecipientInfo{FullName: "Uye", Email: "uye@example.com"}), "uye@example.com", out)

	// Without core's word the record holds.
	if _, err := db.Conn.Exec(ctx, `UPDATE mail_unsubscribes SET created_at = now() - interval '2 hours'`); err != nil {
		t.Fatal(err)
	}
	core.set(func(f *fakeVerdicts) { f.turnedOn = nil })
	expectHeld(t, db, "a core that does not say", enqueuePurposed(t, m, purpose, mailer.RecipientInfo{FullName: "Uye", Email: "uye@example.com"}), "uye@example.com", out)
}

// Core and Keycloak can name different accounts for an address that just
// changed hands: neither one's answer is used for the other. No link is made,
// nobody's turning on opens the address, and the mail does not go.
func TestAnAnswerAboutAnotherAccountIsNotTheRows(t *testing.T) {
	captureMailerLogs(t)
	db, core, m := lastWordQueue(t)
	ctx := context.Background()
	core.set(func(f *fakeVerdicts) { f.accounts["deniz@example.com"] = ayseSub.String() })

	closed, err := m.EnqueueTrackedSingle(ctx, duyuruTo("deniz@example.com", true), nil)
	if err != nil {
		t.Fatal(err)
	}
	expectHeld(t, db, "a closed address", closed, "deniz@example.com", "suppressed: unsubscribed")

	if _, err := db.Conn.Exec(ctx, `DELETE FROM mail_unsubscribes`); err != nil {
		t.Fatal(err)
	}
	open, err := m.EnqueueTrackedSingle(ctx, duyuruTo("deniz@example.com", true), nil)
	if err != nil {
		t.Fatal(err)
	}
	if link := storedLink(t, db, open, "deniz@example.com"); link != "" {
		t.Errorf("link %q, want none", link)
	}
	if taken := preferenceTurn(t, m); len(taken) != 0 {
		t.Errorf("sent %d, want none", len(taken))
	}
	expectHeld(t, db, "an open address", open, "deniz@example.com", "unsubscribe_missing")
}

// A duyuru test mail goes where the send would; a test of any other purpose is
// held by the record as ever.
func TestATestMailFollowsThePersonsLastWord(t *testing.T) {
	captureMailerLogs(t)
	db, template := testMailQueue(t)
	if _, err := db.Conn.Exec(context.Background(), `
		INSERT INTO mail_unsubscribes (address, stream, source, created_at) VALUES ('uye@example.com', 'duyuru', 'link', now() - interval '2 hours')`); err != nil {
		t.Fatal(err)
	}
	core := preferenceCore()
	core.turnedOn = map[string]time.Time{ayseSub.String(): time.Now().Add(-time.Hour)}
	m := preferenceMailer(t, db, core, true)
	if result, err := m.SendTest(context.Background(), testMail(template, islemSend(), "uye@example.com")); err != nil || result.Skipped[0] != mailer.TestSkipUnsubscribed {
		t.Errorf("an islem test: %+v %v", result, err)
	}
	if result, err := m.SendTest(context.Background(), testMail(template, duyuruSend(true), "uye@example.com")); err != nil || result.Queued != 1 {
		t.Fatalf("a duyuru test: %+v %v", result, err)
	}
	if taken := preferenceTurn(t, m); len(taken) != 1 {
		t.Errorf("taken %d, want the test", len(taken))
	}
}
