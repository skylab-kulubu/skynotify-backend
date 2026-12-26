package mailer_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/tracking"
)

// personWorld is Ayşe with two verified addresses, uye@ (her mail goes there)
// and okul@, neither of them ever mailed News; Deniz has one.
type personWorld struct {
	t       *testing.T
	db      *database.Store
	core    *fakeVerdicts
	m       mailer.Transactional
	ahead   atomic.Int64
	listsOf map[string]uuid.UUID
}

func newPersonWorld(t *testing.T) *personWorld {
	t.Helper()
	captureMailerLogs(t)
	w := &personWorld{t: t, db: suppressionQueue(t), core: preferenceCore(), listsOf: map[string]uuid.UUID{}}
	w.core.accounts = map[string]string{"uye@example.com": ayseSub.String(), "okul@example.com": ayseSub.String(), "deniz@example.com": lastWordDeniz.String()}
	w.core.turnedOn = map[string]time.Time{}
	w.m = mailer.NewMailer(w.db, startFakeSMTP(t).config(), mailer.SenderOn,
		mailer.WithSendLanes(mailer.SendLanes{Purpose: true}),
		mailer.WithPreferenceGate(mailer.PreferenceGate{On: true, Core: w.core, Links: skynotifyLinks(t)}),
		operatorTracking(tracking.ModeOn, coreSays(), &fakeAccounts{accounts: map[string]uuid.UUID{
			"uye@example.com": ayseSub, "okul@example.com": ayseSub, "deniz@example.com": lastWordDeniz}}))
	mailer.PrepareTurns(w.m, 50)
	mailer.SetPreferenceTiming(w.m, time.Minute, 2*time.Second, 30*time.Second, 0, func() time.Time { return time.Now().Add(time.Duration(w.ahead.Load())) })
	return w
}

func (w *personWorld) closed(address string, at time.Time) {
	w.t.Helper()
	if _, err := w.db.Conn.Exec(context.Background(), `
		INSERT INTO mail_unsubscribes (address, stream, source, created_at) VALUES ($1, 'duyuru', 'link', $2)
		ON CONFLICT (address, stream) DO UPDATE SET created_at = excluded.created_at`, address, at); err != nil {
		w.t.Fatal(err)
	}
}

func (w *personWorld) turnedOn(sub uuid.UUID, at time.Time) {
	w.core.set(func(f *fakeVerdicts) { f.turnedOn[sub.String()] = at })
}

// later moves the check's clock past what it still knows.
func (w *personWorld) later() { w.ahead.Add(int64(2 * time.Minute)) }

// sends queues a duyuru to address each way there is: an internal list, one
// person, tracked or not, a form's respondents and, when the account's mail
// goes there, a group.
func (w *personWorld) sends(address string, account *uuid.UUID) map[string]uuid.UUID {
	w.t.Helper()
	ctx, purpose, template := context.Background(), duyuruSend(true), initialTemplate
	list, ok := w.listsOf[address]
	if !ok {
		list = uuid.New()
		w.listsOf[address] = list
		if _, err := w.db.Conn.Exec(ctx, `INSERT INTO mailing_lists (id, name) VALUES ($1, $2)`, list, "Liste "+address); err != nil {
			w.t.Fatal(err)
		}
		if _, err := w.db.Conn.Exec(ctx, `
			WITH person AS (INSERT INTO recipients (full_name, email) VALUES ('Uye', $2) RETURNING id)
			INSERT INTO mailing_list_recipients (mail_list_id, recipient_id) SELECT $1, id FROM person`, list, address); err != nil {
			w.t.Fatal(err)
		}
	}
	queued := map[string]uuid.UUID{}
	keep := func(name string, task uuid.UUID, err error) {
		w.t.Helper()
		if err != nil {
			w.t.Fatalf("%s: %v", name, err)
		}
		queued[name] = task
	}
	task, err := w.m.Enqueue(ctx, database.CreateMailTaskParams{SentBy: laneSender, TemplateID: &template, MailListID: &list,
		BodyVariables: []byte(`{"code":"123456"}`), Purpose: purpose.Purpose, Category: purpose.Category, CommercialContentAbsent: purpose.CommercialContentAbsent})
	keep("the list", task, err)
	task, err = w.m.EnqueueTrackedSingle(ctx, duyuruTo(address, false), nil)
	keep("one person", task, err)
	task, err = w.m.EnqueueTrackedSingle(ctx, duyuruTo(address, true), nil)
	keep("one person, tracked", task, err)
	respondents := []mailer.RecipientInfo{{FullName: "Uye", Email: address}}
	task, err = w.m.EnqueueWithRecipients(ctx, mailer.EnqueueWithRecipientsParams{SentBy: laneSender, TemplateID: template,
		BodyVariables: []byte(`{"code":"123456"}`), Recipients: respondents, Purpose: purpose, Tracking: true,
		Preferences: w.m.ResolvePeopleTracking(ctx, respondents)})
	keep("the respondents", task, err)
	if account != nil {
		queued["the group"] = enqueuePurposed(w.t, w.m, purpose, mailer.RecipientInfo{FullName: "Uye", Email: address, Sub: account})
	}
	return queued
}

func (w *personWorld) expect(what, address string, queued map[string]uuid.UUID, status, reason string) {
	w.t.Helper()
	for name, task := range queued {
		if got := rowTo(w.t, w.db, task, address); got.status != status || got.error != reason || got.attempts != 0 {
			w.t.Errorf("%s, %s to %s: %+v, want %s %q", what, name, address, got, status, reason)
		}
	}
}

const leftTheStream = "suppressed: unsubscribed"

// A person closes the announcements, not an address: closed at one of theirs,
// from whatever mail and before they had an account or since, every duyuru send
// stops at the others too, until they turn the category on themselves. So does
// a News send (TestAnAnnouncementClosedBeforeTheAccountStopsNewsToo), and the
// Account Center shows it.
func TestAClosureIsThePersonsWhicheverAddressIsMailed(t *testing.T) {
	for name, tc := range map[string]struct {
		closed, mailed string
		account        *uuid.UUID
	}{
		"the school address closed, the primary mailed": {"okul@example.com", "uye@example.com", &ayseSub},
		"the primary closed, the school address mailed": {"uye@example.com", "okul@example.com", nil},
	} {
		t.Run(name, func(t *testing.T) {
			w := newPersonWorld(t)
			at := time.Now().Add(-2 * time.Hour)
			w.closed(tc.closed, at)
			w.expect("closed", tc.mailed, w.sends(tc.mailed, tc.account), "failed", leftTheStream)
			w.expect("somebody else", "deniz@example.com", w.sends("deniz@example.com", &lastWordDeniz), "pending", "")
			w.turnedOn(ayseSub, at.Add(-time.Hour))
			w.expect("turned on before", tc.mailed, w.sends(tc.mailed, tc.account), "failed", leftTheStream)
			w.turnedOn(ayseSub, at.Add(time.Hour))
			w.later()
			queued := w.sends(tc.mailed, tc.account)
			w.expect("turned on since", tc.mailed, queued, "pending", "")
			if taken := preferenceTurn(t, w.m); len(taken) != len(queued)+5 {
				t.Errorf("sent %d, want the %d and Deniz's five", len(taken), len(queued))
			}
			// The template cuts the name's first byte.
			mail := testMail(initialTemplate, duyuruSend(true), tc.mailed)
			mail.Sample.FullName = "Uye"
			test, err := w.m.SendTest(context.Background(), mail)
			if err != nil || test.Queued != 1 {
				t.Errorf("a test mail once on: %+v %v", test, err)
			}
			w.turnedOn(ayseSub, time.Time{})
			if test, err = w.m.SendTest(context.Background(), mail); err != nil || test.Queued != 0 || test.Skipped[0] != mailer.TestSkipUnsubscribed {
				t.Errorf("a test mail while closed: %+v %v", test, err)
			}
		})
	}
}

// An address two accounts have verified is nobody's: closed, it closes nothing at
// another address of either.
func TestTwoAccountsAddressClosesNobody(t *testing.T) {
	w := newPersonWorld(t)
	w.closed("okul@example.com", time.Now().Add(-2*time.Hour))
	w.core.set(func(f *fakeVerdicts) { f.ambiguous = map[string]bool{"okul@example.com": true} })
	w.expect("two accounts'", "uye@example.com", w.sends("uye@example.com", &ayseSub), "pending", "")
}

// Whose the closed addresses are is asked with the recipients: while core does
// not answer, nothing is queued.
func TestNothingIsQueuedWhileCoreDoesNotSayWhoClosed(t *testing.T) {
	w := newPersonWorld(t)
	w.closed("okul@example.com", time.Now().Add(-2*time.Hour))
	w.core.set(func(f *fakeVerdicts) { f.down = true })
	if _, err := w.m.EnqueueTrackedSingle(context.Background(), duyuruTo("uye@example.com", false), nil); !errors.Is(err, mailer.ErrPreferenceUnavailable) {
		t.Errorf("core down: %v", err)
	}
}

// What waits in the queue is decided again as it goes, by what core and the
// record say then: another address closed meanwhile, the choice taken back, or
// the address another account's now, whose person turned nothing on.
func TestAWaitingMailObeysTheLastWordAsItGoes(t *testing.T) {
	for name, tc := range map[string]struct {
		before, meanwhile func(w *personWorld)
		out               string
	}{
		"another address closed": {func(*personWorld) {}, func(w *personWorld) { w.closed("okul@example.com", time.Now()) }, leftTheStream},
		"taken back, another address closed": {
			func(w *personWorld) {
				w.closed("okul@example.com", time.Now().Add(-2*time.Hour))
				w.turnedOn(ayseSub, time.Now().Add(-time.Hour))
			},
			func(w *personWorld) { w.turnedOn(ayseSub, time.Time{}); w.later() }, leftTheStream},
		"taken back, this address closed": {
			func(w *personWorld) {
				w.closed("uye@example.com", time.Now().Add(-2*time.Hour))
				w.turnedOn(ayseSub, time.Now().Add(-time.Hour))
			},
			func(w *personWorld) { w.turnedOn(ayseSub, time.Time{}); w.later() }, leftTheStream},
		"another account's now": {
			func(w *personWorld) {
				w.closed("uye@example.com", time.Now().Add(-2*time.Hour))
				w.turnedOn(ayseSub, time.Now().Add(-time.Hour))
			},
			func(w *personWorld) {
				w.core.set(func(f *fakeVerdicts) { f.accounts["uye@example.com"] = lastWordDeniz.String() })
				w.later()
			}, leftTheStream},
	} {
		t.Run(name, func(t *testing.T) {
			w := newPersonWorld(t)
			tc.before(w)
			queued := w.sends("uye@example.com", &ayseSub)
			w.expect("queued", "uye@example.com", queued, "pending", "")
			tc.meanwhile(w)
			if taken := preferenceTurn(t, w.m); len(taken) != 0 {
				t.Errorf("sent %d, want none", len(taken))
			}
			w.expect("as it goes", "uye@example.com", queued, "failed", tc.out)
		})
	}
}

// People without an address share nothing: one's closure, at an address the
// send does not mail, keeps the item from them alone.
func TestAClosureIsNotSharedByPeopleWithoutAnAddress(t *testing.T) {
	w := newPersonWorld(t)
	w.closed("okul@example.com", time.Now().Add(-2*time.Hour))
	task, err := w.m.EnqueueWithRecipients(context.Background(), mailer.EnqueueWithRecipientsParams{
		SentBy: laneSender, TemplateID: initialTemplate, BodyVariables: []byte(`{"code":"123456"}`), Purpose: duyuruSend(true),
		Recipients: []mailer.RecipientInfo{{FullName: "Ayşe", Sub: &ayseSub}, {FullName: "Deniz", Sub: &lastWordDeniz}},
		Inbox:      &mailer.InboxSend{Type: mailer.InboxTypeOperator, Message: mailer.InboxMessage{Title: "Buluşma"}, Only: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	for person, want := range map[uuid.UUID]int{ayseSub: 0, lastWordDeniz: 1} {
		if n := count(t, w.db, `SELECT count(*)::int FROM inbox_items WHERE task_id = '`+task.String()+`' AND user_id = '`+person.String()+`'`); n != want {
			t.Errorf("%d items to %s, want %d", n, person, want)
		}
	}
}

// An optional notification of the club's own announcements (the membership
// renewal) is decided again as it goes too: by the person's other addresses, by
// their choice in core and by its being turned on since. A notification with a
// category of its own is not closed by the announcements.
func TestANotificationOfTheAnnouncementsObeysTheLastWordAsItGoes(t *testing.T) {
	for name, tc := range map[string]struct {
		category  string
		meanwhile func(w *personWorld)
		out       string
	}{
		"nothing changed":         {"club.duyuru", func(*personWorld) {}, ""},
		"another address closed":  {"club.duyuru", func(w *personWorld) { w.closed("okul@example.com", time.Now()) }, leftTheStream},
		"the category turned off": {"club.duyuru", func(w *personWorld) { w.core.set(func(f *fakeVerdicts) { f.opted[ayseSub.String()] = "opted_out" }) }, "preference: opted_out"},
		"closed long ago, turned on now": {"club.duyuru", func(w *personWorld) {
			w.closed("okul@example.com", time.Now().Add(-2*time.Hour))
			w.turnedOn(ayseSub, time.Now())
		}, ""},
		"another category's": {"events", func(w *personWorld) { w.closed("okul@example.com", time.Now()) }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			w := newPersonWorld(t)
			task := enqueuePurposed(t, w.m, mailer.SendPurpose{}, mailer.RecipientInfo{FullName: "Uye", Email: "uye@example.com", Sub: &ayseSub, UnsubscribeURL: personLink(ayseSub.String())})
			if _, err := w.db.Conn.Exec(context.Background(), `
				WITH kind AS (INSERT INTO notification_types (key, category, required, default_channels, lane) VALUES ('club.sample', $2, false, '{email}', 'bulk') RETURNING key),
				     sent AS (INSERT INTO notifications (type, sent_by, idempotency_key, request_sha256) SELECT key, 'core', 'k', repeat('0', 64) FROM kind RETURNING id)
				UPDATE mail_tasks SET notification_id = (SELECT id FROM sent) WHERE id = $1`, task, tc.category); err != nil {
				t.Fatal(err)
			}
			tc.meanwhile(w)
			taken := preferenceTurn(t, w.m)
			if got := rowTo(t, w.db, task, "uye@example.com"); got.error != tc.out || (len(taken) == 1) != (tc.out == "") {
				t.Errorf("%d taken, %+v, want %q", len(taken), got, tc.out)
			}
		})
	}
}
