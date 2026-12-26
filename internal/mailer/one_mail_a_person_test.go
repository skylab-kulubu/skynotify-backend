package mailer_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/consent"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/tracking"
)

const (
	denizPrimary  = "deniz@example.com"
	denizSchool   = "deniz@std.example.edu"
	denizPersonal = "deniz.kisisel@example.com"

	samePerson = "suppressed: same_person"
)

// everyAddressConsented is Deniz having consented apart at each address, with
// no account's consent.
func everyAddressConsented(core *fakeConsents) {
	core.audiences = map[string][]consent.Item{}
	for _, address := range []string{denizPrimary, denizSchool, denizPersonal} {
		core.audiences[consent.PurposeEventInvitations] = append(core.audiences[consent.PurposeEventInvitations],
			consent.Item{Email: address, TextVersion: "davet-v2", WithdrawURL: denizWithdraw})
		core.audiences[consent.PurposePromotional] = append(core.audiences[consent.PurposePromotional],
			consent.Item{Email: address, TextVersion: "tanitim-v1", WithdrawURL: denizWithdraw})
	}
}

func denizIsAMember(core *fakeConsents) {
	core.audiences = nil
	core.members = map[string]bool{denizPrimary: true, denizSchool: true, denizPersonal: true}
}

func denizPaidTheYear(core *fakeConsents) {
	core.audiences = nil
	core.yearMembers = map[string]bool{denizPrimary: true, denizSchool: true, denizPersonal: true}
}

func expectSamePerson(t *testing.T, db *database.Store, task uuid.UUID, email string) {
	t.Helper()
	if got := rowTo(t, db, task, email); got.status != "failed" || got.error != samePerson || got.attempts != 0 {
		t.Errorf("%s: %+v, want failed with %s and nothing tried", email, got, samePerson)
	}
}

// parkRow keeps a row from the next turns, as a full budget does; dueRow gives
// it back.
func parkRow(t *testing.T, db *database.Store, task uuid.UUID, email string) {
	t.Helper()
	setDue(t, db, task, email, "NOW() + INTERVAL '1 hour'")
}

func dueRow(t *testing.T, db *database.Store, task uuid.UUID, email string) {
	t.Helper()
	setDue(t, db, task, email, "NOW()")
}

func setDue(t *testing.T, db *database.Store, task uuid.UUID, email, at string) {
	t.Helper()
	if _, err := db.Conn.Exec(context.Background(), `UPDATE mail_queue SET next_attempt_at = `+at+` WHERE task_id = $1 AND recipient_email = $2`, task, email); err != nil {
		t.Fatal(err)
	}
}

// Whoever answered a form with several of their addresses gets one mail of the
// send, whatever lets it go: a team, the year's fee, a consent at each address,
// the account's own, or two of them at once. The others say why.
func TestAPersonGetsOneMailOfASendWhateverLetsItGo(t *testing.T) {
	captureMailerLogs(t)
	for name, tc := range map[string]struct {
		change      func(core *fakeConsents)
		promotional bool
	}{
		"a team's member":                    {change: denizIsAMember},
		"a member of the year":               {change: denizPaidTheYear},
		"a consent at each address":          {change: everyAddressConsented},
		"the account's consent":              {change: func(*fakeConsents) {}},
		"a promotional consent at each":      {change: everyAddressConsented, promotional: true},
		"the account's consent and one more": {change: func(core *fakeConsents) { addConsent(core, denizSchool) }},
		"a team at one address, a consent at another": {change: func(core *fakeConsents) {
			core.audiences = nil
			addConsent(core, denizSchool)
			core.members = map[string]bool{denizPrimary: true, denizPersonal: true}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			db := suppressionQueue(t)
			core := denizCore()
			tc.change(core)
			m := gatedMailer(t, db, mailer.ConsentGate{Promotional: true, Core: core}, purposesOn())
			answered := []string{denizSchool, denizPrimary, denizPersonal}
			task := enqueueToForm(t, db, m, initialTemplate, duyuruSend(!tc.promotional), answeredWith(answered...)...)
			taken := takenTo(append(gatedTurn(t, m), gatedTurn(t, m)...))
			if len(taken) != 1 {
				t.Errorf("taken %d, want one mail to the person", len(taken))
			}
			for _, email := range answered {
				if taken[email].ID == uuid.Nil {
					expectSamePerson(t, db, task, email)
				}
			}
		})
	}
}

func addConsent(core *fakeConsents, address string) {
	if core.audiences == nil {
		core.audiences = map[string][]consent.Item{}
	}
	core.audiences[consent.PurposeEventInvitations] = append(core.audiences[consent.PurposeEventInvitations],
		consent.Item{Email: address, TextVersion: "davet-v2", WithdrawURL: denizWithdraw})
}

// Only an account core names is a person: addresses that are no account's, or
// two accounts', go each by its own consent, and two people get a mail each.
// Another send is another mail.
func TestOnlyAKnownPersonGetsOneMail(t *testing.T) {
	captureMailerLogs(t)
	for name, change := range map[string]func(core *fakeConsents){
		"no account's": func(core *fakeConsents) { core.accounts, core.subs = nil, nil },
		"two accounts'": func(core *fakeConsents) {
			core.subs = nil
			core.refused = map[string]string{"club:duyuru " + denizSchool: consent.ReasonAmbiguous, "club:duyuru " + denizPrimary: consent.ReasonAmbiguous}
		},
		"two people's": func(core *fakeConsents) { core.subs[denizSchool] = "7d3c1f6e-0000-4000-8000-000000000002" },
	} {
		t.Run(name, func(t *testing.T) {
			db := suppressionQueue(t)
			core := denizCore()
			everyAddressConsented(core)
			change(core)
			m := gatedMailer(t, db, mailer.ConsentGate{Core: core}, purposesOn())
			enqueueToForm(t, db, m, initialTemplate, duyuruSend(true), answeredWith(denizSchool, denizPrimary)...)
			if taken := append(gatedTurn(t, m), gatedTurn(t, m)...); len(taken) != 2 {
				t.Errorf("taken %d, want both", len(taken))
			}
		})
	}
	t.Run("another send", func(t *testing.T) {
		db := suppressionQueue(t)
		core := denizCore()
		denizIsAMember(core)
		m := gatedMailer(t, db, mailer.ConsentGate{Core: core}, purposesOn())
		for range 2 {
			enqueueToForm(t, db, m, initialTemplate, duyuruSend(true), answeredWith(denizSchool)...)
			if taken := gatedTurn(t, m); len(taken) != 1 {
				t.Errorf("taken %d, want this send's", len(taken))
			}
		}
	})
}

// A send stopped halfway and taken up by another process, which remembers
// nothing, does not mail the person at their other address, whatever core says
// by then: who got the mail is written on the row. The row itself, put back
// before it went, still goes.
func TestAStoppedSendRemembersWhoGotIt(t *testing.T) {
	captureMailerLogs(t)
	for name, tc := range map[string]struct {
		who     func(core *fakeConsents)
		since   func(core *fakeConsents)
		outcome string
	}{
		"nothing changed": {who: denizIsAMember, outcome: `status = 'sent', sent_at = NOW()`},
		"the first address's consent was withdrawn": {who: everyAddressConsented, outcome: `status = 'sent', sent_at = NOW()`,
			since: func(core *fakeConsents) { core.audiences = nil; addConsent(core, denizPersonal) }},
		"the first address is theirs no more": {who: denizIsAMember, outcome: `status = 'sent', sent_at = NOW()`,
			since: func(core *fakeConsents) { delete(core.accounts, denizSchool); delete(core.subs, denizSchool) }},
		"the account consented since": {who: denizIsAMember, outcome: `status = 'sent', sent_at = NOW()`,
			since: func(core *fakeConsents) {
				core.members = nil
				core.audiences = map[string][]consent.Item{consent.PurposeEventInvitations: {
					{Email: denizPersonal, Sub: denizSub, TextVersion: "davet-v2", WithdrawURL: denizWithdraw}}}
			}},
		"it may have gone out": {who: denizIsAMember,
			outcome: `status = 'failed', error = 'uncertain: lease_expired', failure_class = 'uncertain'`},
		"it is tried again": {who: denizIsAMember,
			outcome: `status = 'pending', attempts = 1, claimed_by = NULL, claimed_at = NULL, next_attempt_at = NOW()`},
	} {
		t.Run(name, func(t *testing.T) {
			db := suppressionQueue(t)
			core := denizCore()
			tc.who(core)
			m := gatedMailer(t, db, mailer.ConsentGate{Core: core}, purposesOn())
			task := enqueueToForm(t, db, m, initialTemplate, duyuruSend(true), answeredWith(denizSchool, denizPersonal)...)
			parkRow(t, db, task, denizPersonal)
			if taken := takenTo(gatedTurn(t, m)); len(taken) != 1 || taken[denizSchool].ID == uuid.Nil {
				t.Fatalf("the first address: taken %d, want it alone", len(taken))
			}
			if _, err := db.Conn.Exec(context.Background(), `UPDATE mail_queue SET `+tc.outcome+` WHERE task_id = $1 AND recipient_email = $2`, task, denizSchool); err != nil {
				t.Fatal(err)
			}
			if tc.since != nil {
				tc.since(core)
			}

			again := gatedMailer(t, db, mailer.ConsentGate{Core: core}, purposesOn())
			dueRow(t, db, task, denizPersonal)
			taken := takenTo(append(gatedTurn(t, again), gatedTurn(t, again)...))
			if taken[denizPersonal].ID != uuid.Nil {
				t.Error("the person got a second mail, at their other address")
			}
			expectSamePerson(t, db, task, denizPersonal)
			if goes := taken[denizSchool].ID != uuid.Nil; goes != (name == "it is tried again") {
				t.Errorf("the first address taken again: %v", goes)
			}
		})
	}
}

// Whose address it is decides whether another one goes, so a respondent's mail
// waits for core's word even when the address itself consented.
func TestARespondentsMailWaitsForWhoseAddressItIs(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	core := denizCore()
	everyAddressConsented(core)
	core.resolveDown = true
	m := gatedMailer(t, db, mailer.ConsentGate{Core: core}, purposesOn())
	task := enqueueToForm(t, db, m, initialTemplate, duyuruSend(true), answeredWith(denizSchool)...)
	if taken := gatedTurn(t, m); len(taken) != 0 {
		t.Errorf("taken %d, want none before core says whose it is", len(taken))
	}
	waitingRow(t, db, task, denizSchool, 0)
}

// An address that gets no mail of the send holds no one back: the person's
// other address goes.
func TestAnAddressThatGetsNothingHoldsNoOtherBack(t *testing.T) {
	captureMailerLogs(t)
	for name, who := range map[string]func(core *fakeConsents){"a member": denizIsAMember, "the account's consent": func(*fakeConsents) {}} {
		t.Run(name, func(t *testing.T) {
			db := suppressionQueue(t)
			if _, err := db.Conn.Exec(context.Background(),
				`INSERT INTO mail_suppressions (address, source, reason_code) VALUES ($1, 'dsn', '5.1.1')`, denizPrimary); err != nil {
				t.Fatal(err)
			}
			core := denizCore()
			who(core)
			m := gatedMailer(t, db, mailer.ConsentGate{Core: core}, purposesOn())
			enqueueToForm(t, db, m, initialTemplate, duyuruSend(true), answeredWith(denizPrimary, denizSchool)...)
			if taken := takenTo(gatedTurn(t, m)); len(taken) != 1 || taken[denizSchool].ID == uuid.Nil {
				t.Errorf("taken %d, want the address that can be mailed", len(taken))
			}
		})
	}
}

// A mail that goes by the account's consent alone waits for the row of the
// address that consent mails, and says same_person only once that one goes: when
// it cannot, this one does.
func TestTheConsentsOwnAddressIsWaitedFor(t *testing.T) {
	captureMailerLogs(t)
	for name, tc := range map[string]struct {
		outcome string
		goes    string
	}{
		"it goes":        {outcome: `next_attempt_at = NOW()`, goes: denizPrimary},
		"it went":        {outcome: `status = 'sent', sent_at = NOW()`},
		"it cannot go":   {outcome: `status = 'failed', error = 'suppressed: dsn 5.1.1', failure_class = 'suppressed'`, goes: denizSchool},
		"it still waits": {outcome: `next_attempt_at = NOW() + INTERVAL '1 hour'`},
	} {
		t.Run(name, func(t *testing.T) {
			db := suppressionQueue(t)
			m := gatedMailer(t, db, mailer.ConsentGate{Core: denizCore()}, purposesOn())
			task := enqueueToForm(t, db, m, initialTemplate, duyuruSend(true), answeredWith(denizSchool, denizPrimary)...)
			parkRow(t, db, task, denizPrimary)
			if taken := append(gatedTurn(t, m), gatedTurn(t, m)...); len(taken) != 0 {
				t.Fatalf("taken %d before the consent's own address, want none", len(taken))
			}
			waitingRow(t, db, task, denizSchool, 50*time.Second)

			if _, err := db.Conn.Exec(context.Background(), `UPDATE mail_queue SET `+tc.outcome+` WHERE task_id = $1 AND recipient_email = $2`, task, denizPrimary); err != nil {
				t.Fatal(err)
			}
			dueRow(t, db, task, denizSchool)
			taken := takenTo(append(gatedTurn(t, m), gatedTurn(t, m)...))
			if tc.goes == "" && len(taken) != 0 || tc.goes != "" && (len(taken) != 1 || taken[tc.goes].ID == uuid.Nil) {
				t.Errorf("taken %d, want %q alone", len(taken), tc.goes)
			}
			switch {
			case name == "it still waits":
				waitingRow(t, db, task, denizSchool, 50*time.Second)
			case tc.goes != denizSchool:
				// Put back while core was asked whose the other address is.
				dueRow(t, db, task, denizSchool)
				if taken := gatedTurn(t, m); len(taken) != 0 {
					t.Errorf("taken %d after the consent's own address went, want none", len(taken))
				}
				expectSamePerson(t, db, task, denizSchool)
			}
		})
	}
}

// Turning the announcements off in the Account Center is the person's too: the
// send reaches them at none of the addresses they answered with, whether they
// did before it was queued or after.
func TestWhoTurnedItOffGetsTheSendAtNoAddress(t *testing.T) {
	captureMailerLogs(t)
	for name, later := range map[string]bool{"before it was queued": false, "after": true} {
		t.Run(name, func(t *testing.T) {
			db := suppressionQueue(t)
			core := denizCore()
			denizIsAMember(core)
			verdicts := preferenceCore()
			verdicts.accounts = map[string]string{denizPrimary: denizSub, denizSchool: denizSub}
			off := map[string]string{denizSub: consent.ReasonOptedOut}
			if !later {
				verdicts.opted = off
			}
			m := gatedMailer(t, db, mailer.ConsentGate{Core: core}, purposesOn(),
				mailer.WithPreferenceGate(mailer.PreferenceGate{On: true, Core: verdicts, Links: skynotifyLinks(t)}))
			var ahead atomic.Int64
			mailer.SetPreferenceTiming(m, time.Minute, 2*time.Second, 30*time.Second, 0, func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) })
			task := enqueueToForm(t, db, m, initialTemplate, duyuruSend(true), answeredWith(denizSchool, denizPrimary)...)
			if later {
				verdicts.set(func(f *fakeVerdicts) { f.opted = off })
				ahead.Store(int64(2 * time.Minute))
			}
			for range 3 {
				if taken := preferenceTurn(t, m); len(taken) != 0 {
					t.Errorf("taken %d, want none", len(taken))
				}
				mailer.WaitConsentFetches(m)
			}
			for _, email := range []string{denizSchool, denizPrimary} {
				if got := rowTo(t, db, task, email); got.status != "failed" || got.error != "preference: opted_out" || got.attempts != 0 {
					t.Errorf("%s: %+v, want failed with preference: opted_out", email, got)
				}
			}
		})
	}
}

// Leaving the announcements is the person's, not the address's: who left at one
// of the addresses they answered with gets the send at no other, whatever lets
// it go, also when they left after it was queued. Another person's closure
// holds nobody back.
func TestWhoLeftAtOneAddressGetsTheSendAtNoOther(t *testing.T) {
	captureMailerLogs(t)
	const left = "suppressed: unsubscribed"
	both := []string{denizPrimary, denizSchool}
	for name, tc := range map[string]struct {
		who         func(core *fakeConsents)
		answered    []string
		closed      string
		later       bool
		promotional bool
		goes        bool
	}{
		"a member":                      {who: denizIsAMember, answered: both, closed: denizSchool},
		"a member of the year":          {who: denizPaidTheYear, answered: both, closed: denizSchool},
		"the account's consent":         {who: func(*fakeConsents) {}, answered: both, closed: denizSchool},
		"a consent at each":             {who: everyAddressConsented, answered: both, closed: denizSchool},
		"a promotional consent at each": {who: everyAddressConsented, answered: both, closed: denizSchool, promotional: true},
		"left after it was queued":      {who: denizIsAMember, answered: both, closed: denizSchool, later: true},
		"a member, the consent's address": {who: func(core *fakeConsents) { core.members = map[string]bool{denizSchool: true} },
			answered: []string{denizSchool}, closed: denizPrimary},
		"another person's address": {who: func(core *fakeConsents) {
			denizIsAMember(core)
			core.subs[denizSchool] = "7d3c1f6e-0000-4000-8000-000000000002"
		}, answered: both, closed: denizSchool, goes: true},
	} {
		t.Run(name, func(t *testing.T) {
			db := suppressionQueue(t)
			core := denizCore()
			tc.who(core)
			leave := func() {
				t.Helper()
				if _, err := db.Conn.Exec(context.Background(),
					`INSERT INTO mail_unsubscribes (address, stream, source) VALUES ($1, 'duyuru', 'link')`, tc.closed); err != nil {
					t.Fatal(err)
				}
			}
			if !tc.later {
				leave()
			}
			m := gatedMailer(t, db, mailer.ConsentGate{Promotional: true, Core: core}, purposesOn())
			task := enqueueToForm(t, db, m, initialTemplate, duyuruSend(!tc.promotional), answeredWith(tc.answered...)...)
			if tc.later {
				leave()
			}
			taken := takenTo(append(gatedTurn(t, m), gatedTurn(t, m)...))
			for _, email := range tc.answered {
				if tc.goes && email != tc.closed {
					if len(taken) != 1 || taken[email].ID == uuid.Nil {
						t.Errorf("taken %d, want %s", len(taken), email)
					}
					continue
				}
				if got := rowTo(t, db, task, email); taken[email].ID != uuid.Nil || got.status != "failed" || got.error != left || got.attempts != 0 {
					t.Errorf("%s: %+v, want failed with %s and nothing tried", email, got, left)
				}
			}
		})
	}
}

// With tracking and the bulk preference check on, Keycloak knows one of the
// person's addresses by its account and the other not, and core's preference is
// asked by address: still one mail, and none to who turned the category off.
// Which address gets it is open: the row asked about by its account waits a
// turn for core's answer, and the first turn to let a row go decides.
func TestATrackedPersonOfTwoAddressesGetsOneMail(t *testing.T) {
	captureMailerLogs(t)
	for name, off := range map[string]bool{"wants it": false, "turned it off": true} {
		t.Run(name, func(t *testing.T) {
			db := suppressionQueue(t)
			core := denizCore()
			denizIsAMember(core)
			verdicts := preferenceCore()
			verdicts.accounts = map[string]string{denizPrimary: denizSub, denizSchool: denizSub}
			if off {
				verdicts.opted = map[string]string{denizSub: consent.ReasonOptedOut}
			}
			m := gatedMailer(t, db, mailer.ConsentGate{Core: core}, purposesOn(),
				mailer.WithPreferenceGate(mailer.PreferenceGate{On: true, Core: verdicts, Links: skynotifyLinks(t)}),
				operatorTracking(tracking.ModeOn, coreSays(), &fakeAccounts{accounts: map[string]uuid.UUID{denizPrimary: uuid.MustParse(denizSub)}}))
			mailer.SetPreferenceTiming(m, time.Minute, 2*time.Second, 30*time.Second, 0, nil)
			task := enqueueToForm(t, db, m, initialTemplate, duyuruSend(true), answeredWith(denizSchool, denizPrimary)...)
			var taken []database.MailQueue
			for range 3 {
				taken = append(taken, preferenceTurn(t, m)...)
				mailer.WaitConsentFetches(m)
			}
			if off {
				if len(taken) != 0 {
					t.Errorf("taken %d, want none", len(taken))
				}
				return
			}
			if len(taken) != 1 {
				t.Fatalf("taken %d, want one", len(taken))
			}
			other := denizSchool
			if taken[0].RecipientEmail == denizSchool {
				other = denizPrimary
			}
			expectSamePerson(t, db, task, other)
		})
	}
}
