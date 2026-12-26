package mailer_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/consent"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
)

// The mail of a send of many: core is asked about the send's waiting rows
// together, so a send longer than an answer lasts still ends.

// handClock is a clock moved by hand, read by the fetches too.
type handClock struct{ at atomic.Int64 }

func newHandClock() *handClock {
	c := &handClock{}
	c.at.Store(time.Now().UnixNano())
	return c
}

func (c *handClock) now() time.Time              { return time.Unix(0, c.at.Load()) }
func (c *handClock) advance(after time.Duration) { c.at.Add(int64(after)) }

// manyWorld is a send to many people whom one gate, or both, ask core about.
type manyWorld struct {
	db    *database.Store
	m     mailer.Transactional
	clock *handClock
	logs  *mailerLogs
	task  uuid.UUID
	// verdicts and consents are core, as each gate asks it.
	verdicts *fakeVerdicts
	consents *fakeConsents
	// asked is how many recipients each question to core named.
	asked func() []int
	// leave: the people at addresses may not get the mail from now on.
	leave func(addresses ...string)
	// down: core answers nothing; panics: asking it panics.
	down, panics func(on bool)
}

func manyAddress(i int) string { return fmt.Sprintf("kisi%04d@example.com", i) }

func namedIn(calls []string, prefix string) []int {
	var asked []int
	for _, call := range calls {
		if strings.HasPrefix(call, prefix) {
			asked = append(asked, strings.Count(call, ",")+1)
		}
	}
	return asked
}

// manyWorlds queues a send to people under each gate, for slots workers, core's
// answers older than they last: nothing of what the queueing learnt holds.
func manyWorlds(t *testing.T, people, slots int, run func(t *testing.T, w manyWorld)) {
	t.Helper()
	logs := captureMailerLogs(t)
	for _, name := range []string{"the preference", "the consent", "both"} {
		t.Run(name, func(t *testing.T) {
			db := suppressionQueue(t)
			verdicts := preferenceCore()
			consents := &fakeConsents{accounts: map[string]bool{}, members: map[string]bool{}}
			subs := map[string]string{}
			recipients := make([]mailer.RecipientInfo, people)
			for i := range recipients {
				address := manyAddress(i)
				subs[address] = uuid.NewString()
				verdicts.accounts[address] = subs[address]
				consents.accounts[address], consents.members[address] = true, true
				recipients[i] = mailer.RecipientInfo{FullName: "Uye", Email: address}
			}
			preference, consented := name != "the consent", name != "the preference"
			m := mailer.NewMailer(db, startFakeSMTP(t).config(), mailer.SenderOn, purposesOn(),
				mailer.WithPreferenceGate(mailer.PreferenceGate{On: preference, Core: verdicts, Links: skynotifyLinks(t)}),
				mailer.WithConsentGate(mailer.ConsentGate{Core: consents}))
			mailer.PrepareTurns(m, slots)
			clock := newHandClock()
			mailer.SetPreferenceTiming(m, time.Minute, 2*time.Second, 30*time.Second, 0, clock.now)
			mailer.SetConsentTiming(m, time.Minute, 2*time.Second, 30*time.Second, 0, clock.now)
			w := manyWorld{db: db, m: m, clock: clock, logs: logs}
			if consented {
				w.task = enqueueToForm(t, db, m, initialTemplate, duyuruSend(true), recipients...)
			} else {
				w.task = enqueuePurposed(t, m, duyuruSend(true), recipients...)
			}
			w.verdicts, w.consents = verdicts, consents
			queueing := len(verdicts.calls())
			w.asked = func() []int {
				return append(namedIn(verdicts.calls()[queueing:], "club:duyuru "), namedIn(consents.calls(), "resolve ")...)
			}
			w.leave = func(addresses ...string) {
				for _, address := range addresses {
					verdicts.set(func(f *fakeVerdicts) { f.opted[subs[address]] = consent.ReasonOptedOut })
					consents.mu.Lock()
					consents.members[address] = false
					consents.mu.Unlock()
				}
			}
			w.down = func(down bool) {
				verdicts.set(func(f *fakeVerdicts) { f.down = down })
				consents.mu.Lock()
				consents.down = down
				consents.mu.Unlock()
			}
			w.panics = func(on bool) {
				verdicts.set(func(f *fakeVerdicts) { f.panics = on })
				consents.mu.Lock()
				consents.panics = on
				consents.mu.Unlock()
			}
			clock.advance(time.Minute)
			run(t, w)
		})
	}
}

// turn is one turn and the questions it began. A row put back for later is
// due again: the turns stand for the time it waits.
func (w manyWorld) turn(t *testing.T) []string {
	t.Helper()
	if _, err := w.db.Conn.Exec(context.Background(),
		`UPDATE mail_queue SET next_attempt_at = NOW() WHERE status = 'pending' AND next_attempt_at > NOW()`); err != nil {
		t.Fatal(err)
	}
	var taken []string
	for _, row := range mailer.Turn(context.Background(), w.m) {
		taken = append(taken, row.RecipientEmail)
	}
	mailer.WaitConsentFetches(w.m)
	mailer.WaitPreferenceFetches(w.m)
	return taken
}

// finish takes turns, step apart, until no row waits: whom they mailed. A send
// still waiting after most turns never ends.
func (w manyWorld) finish(t *testing.T, step time.Duration, most int) []string {
	t.Helper()
	var mailed []string
	for range most {
		if len(w.pending(t)) == 0 {
			slices.Sort(mailed)
			return mailed
		}
		mailed = append(mailed, w.turn(t)...)
		w.clock.advance(step)
	}
	t.Fatalf("after %d turns %d mailed and %d still wait, core asked %d times: the send does not end", most, len(mailed), len(w.pending(t)), len(w.asked()))
	return nil
}

func (w manyWorld) pending(t *testing.T) []string {
	t.Helper()
	rows, err := w.db.Conn.Query(context.Background(),
		`SELECT recipient_email FROM mail_queue WHERE task_id = $1 AND status = 'pending' ORDER BY recipient_email`, w.task)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var waiting []string
	for rows.Next() {
		var address string
		if err := rows.Scan(&address); err != nil {
			t.Fatal(err)
		}
		waiting = append(waiting, address)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return waiting
}

func expectEveryoneOnce(t *testing.T, mailed []string, people int) {
	t.Helper()
	if once := slices.Compact(slices.Clone(mailed)); len(mailed) != people || len(once) != people {
		t.Errorf("%d mails to %d people, want one to each of %d", len(mailed), len(once), people)
	}
}

// Sixty people, seven a turn, ten seconds apart: a round of the queue outlasts
// core's answers (a minute), and the send still ends.
func TestASendLongerThanAnAnswerLastsEnds(t *testing.T) {
	const people = 60
	manyWorlds(t, people, 10, func(t *testing.T, w manyWorld) {
		expectEveryoneOnce(t, w.finish(t, 10*time.Second, 60), people)
		if asked := w.asked(); len(asked) > 8 {
			t.Errorf("core asked %d times (%v), want a question a gate each time its answers grow old", len(asked), asked)
		}
	})
}

// A question names at most a page of people (consent.ResolveBatch), and a send
// asks as many as it has pages, not one for every few people.
func TestCoreIsAskedByThePageNotByThePerson(t *testing.T) {
	for people, pages := range map[int]int{300: 1, 2300: 3} {
		t.Run(fmt.Sprint(people), func(t *testing.T) {
			manyWorlds(t, people, 100, func(t *testing.T, w manyWorld) {
				expectEveryoneOnce(t, w.finish(t, time.Millisecond, 120), people)
				gates := 1
				if strings.HasSuffix(t.Name(), "/both") {
					gates = 2
				}
				asked := w.asked()
				// One more at most: the rows a page left waiting are at the end.
				if len(asked) > gates*(pages+1) {
					t.Errorf("core asked %d times (%v), want about %d", len(asked), asked, gates*pages)
				}
				if slices.Max(asked) > consent.ResolveBatch {
					t.Errorf("a question names %d, more than core takes", slices.Max(asked))
				}
			})
		})
	}
}

// Whoever leaves while the send is under way gets nothing from it once core's
// answer about them is a minute old; the others do.
func TestWhoLeavesDuringASendGetsNothing(t *testing.T) {
	const people = 60
	manyWorlds(t, people, 10, func(t *testing.T, w manyWorld) {
		var mailed []string
		for range 4 {
			mailed = append(mailed, w.turn(t)...)
		}
		waiting := w.pending(t)
		if len(mailed) == 0 || len(waiting) < 10 {
			t.Fatalf("%d mailed and %d waiting, want the send under way", len(mailed), len(waiting))
		}
		left := waiting[:len(waiting)/2]
		w.leave(left...)
		w.clock.advance(time.Minute)
		mailed = append(mailed, w.finish(t, 10*time.Second, 60)...)
		slices.Sort(mailed)
		expectEveryoneOnce(t, mailed, people-len(left))
		for _, address := range left {
			if got := rowTo(t, w.db, w.task, address); slices.Contains(mailed, address) || got.status != "failed" || got.attempts != 0 {
				t.Errorf("%s left before their mail: %+v, want it held, nothing tried", address, got)
			}
		}
	})
}

// While core does not answer nobody is mailed or failed, and core is asked
// once until its breaker closes; the send then goes to everyone.
func TestASendWaitsWhileCoreIsDown(t *testing.T) {
	const people = 40
	manyWorlds(t, people, 10, func(t *testing.T, w manyWorld) {
		w.down(true)
		for range 4 {
			if mailed := w.turn(t); len(mailed) != 0 {
				t.Errorf("mailed %v while core said nothing", mailed)
			}
		}
		if asked, waiting := w.asked(), w.pending(t); len(asked) > 1 || len(waiting) != people {
			t.Errorf("core asked %d times and %d wait, want one question and all %d waiting", len(asked), len(waiting), people)
		}
		mailer.Turn(context.Background(), w.m)
		var later int
		if err := w.db.Conn.QueryRow(context.Background(),
			`SELECT count(*) FROM mail_queue WHERE task_id = $1 AND next_attempt_at > NOW() + INTERVAL '50 seconds'`, w.task).Scan(&later); err != nil || later == 0 {
			t.Errorf("%d rows wait a minute (%v), want those taken while the breaker is open", later, err)
		}
		w.down(false)
		w.clock.advance(30 * time.Second)
		expectEveryoneOnce(t, w.finish(t, time.Second, 60), people)
	})
}

// smallCore answers no question about more than most recipients, as a core too
// slow for a full page.
type smallCore struct {
	*fakeVerdicts
	most int
}

func (s smallCore) Resolve(ctx context.Context, category string, recipients []consent.Recipient) ([]consent.Result, error) {
	if len(recipients) > s.most {
		return nil, errors.New("core answered 503")
	}
	return s.fakeVerdicts.Resolve(ctx, category, recipients)
}

// Core failing a full page does not stop the send: the next questions name
// fewer.
func TestACoreTooSlowForAPageIsAskedLess(t *testing.T) {
	captureMailerLogs(t)
	const people = 40
	db := suppressionQueue(t)
	core := &smallCore{fakeVerdicts: preferenceCore(), most: consent.ResolveBatch}
	recipients := make([]mailer.RecipientInfo, people)
	for i := range recipients {
		sub := uuid.New()
		recipients[i] = mailer.RecipientInfo{FullName: "Uye", Email: manyAddress(i), Sub: &sub}
	}
	m := mailer.NewMailer(db, startFakeSMTP(t).config(), mailer.SenderOn, purposesOn(),
		mailer.WithPreferenceGate(mailer.PreferenceGate{On: true, Core: core, Links: skynotifyLinks(t)}))
	mailer.PrepareTurns(m, 10)
	clock := newHandClock()
	mailer.SetPreferenceTiming(m, time.Minute, 2*time.Second, 30*time.Second, 0, clock.now)
	w := manyWorld{db: db, m: m, clock: clock, asked: func() []int { return namedIn(core.calls(), "club:duyuru ") }}
	w.task = enqueuePurposed(t, m, duyuruSend(true), recipients...)
	core.most = 20
	clock.advance(time.Minute)
	expectEveryoneOnce(t, w.finish(t, 10*time.Second, 200), people)
}

// A team's send is asked about in its own category from the start: a respondent
// who left the announcements and turned the team's on since waits for one
// answer of core, as everyone else.
func TestWhoTurnedATeamsMailBackOnWaitsForOneAnswer(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	team, left := "team:9b1f6c1e-0000-4000-8000-0000000000aa:duyuru", time.Now().Add(-2*time.Hour)
	if _, err := db.Conn.Exec(context.Background(),
		`INSERT INTO mail_unsubscribes (address, stream, source, created_at) VALUES ($1, 'duyuru', 'link', $2)`, denizPrimary, left); err != nil {
		t.Fatal(err)
	}
	core := denizCore()
	core.turnedOn = map[string]time.Time{team + " " + denizSub: left.Add(time.Hour)}
	m := gatedMailer(t, db, mailer.ConsentGate{Core: core}, purposesOn())
	purpose := duyuruSend(true)
	purpose.Category = &team
	enqueueToForm(t, db, m, initialTemplate, purpose, answeredWith(denizSchool)...)
	if taken := takenTo(gatedTurn(t, m)); taken[denizSchool].ID == uuid.Nil {
		t.Errorf("not taken after one round of questions: %v", core.calls())
	}
}

// asNotification makes the send of task a notification's, of a type of
// category.
func asNotification(t *testing.T, db *database.Store, task uuid.UUID, category string, required bool) {
	t.Helper()
	key := "ornek." + strings.ReplaceAll(task.String(), "-", "")
	if _, err := db.Conn.Exec(context.Background(), `
		WITH kind AS (INSERT INTO notification_types (key, category, required, default_channels, lane) VALUES ($2, $3, $4, '{email}', 'bulk') RETURNING key),
		     sent AS (INSERT INTO notifications (type, sent_by, idempotency_key, request_sha256) SELECT key, 'core', key, repeat('0', 64) FROM kind RETURNING id)
		UPDATE mail_tasks SET notification_id = (SELECT id FROM sent) WHERE id = $1`, task, key, category, required); err != nil {
		t.Fatal(err)
	}
}

// sendAndNext queues a duyuru send to one member and, after it, the rows next
// queues; the lane takes one row a turn, and core's answers of the queueing are
// too old.
func sendAndNext(t *testing.T, next func(db *database.Store, m mailer.Transactional)) (manyWorld, *fakeVerdicts) {
	t.Helper()
	db, core, clock := suppressionQueue(t), preferenceCore(), newHandClock()
	m := preferenceMailer(t, db, core, true)
	mailer.PrepareTurns(m, 2)
	mailer.SetPreferenceTiming(m, time.Minute, 2*time.Second, 30*time.Second, 0, clock.now)
	w := manyWorld{db: db, m: m, clock: clock}
	w.task = enqueuePurposed(t, m, duyuruSend(true), mailer.RecipientInfo{FullName: "Uye", Email: "uye@example.com"})
	next(db, m)
	core.set(func(f *fakeVerdicts) { f.asked = nil })
	clock.advance(time.Minute)
	return w, core
}

// A notification of the club's announcements waits in the queue behind a duyuru
// send: its send names no category, its type does, and core is asked about both
// in one question.
func TestANotificationOfTheAnnouncementsIsAskedWithTheNextRows(t *testing.T) {
	captureMailerLogs(t)
	zeynep := uuid.New()
	w, core := sendAndNext(t, func(db *database.Store, m mailer.Transactional) {
		task := enqueuePurposed(t, m, mailer.SendPurpose{}, mailer.RecipientInfo{FullName: "Zeynep", Email: "zeynep@example.com", Sub: &zeynep, UnsubscribeURL: personLink(zeynep.String())})
		asNotification(t, db, task, "club.duyuru", false)
	})
	var taken []string
	for range 4 {
		taken = append(taken, w.turn(t)...)
	}
	slices.Sort(taken)
	if !slices.Equal(taken, []string{"uye@example.com", "zeynep@example.com"}) {
		t.Errorf("taken %v, want both", taken)
	}
	if asked := core.calls(); len(asked) != 1 || !strings.Contains(asked[0], "uye@example.com") || !strings.Contains(asked[0], zeynep.String()) {
		t.Errorf("core asked %v, want one question about both", asked)
	}
}

// Some rows of the lane have a send without a category. One waiting behind a
// send core is asked about does not stop the question.
func TestARowWithoutACategoryDoesNotStopTheQuestion(t *testing.T) {
	captureMailerLogs(t)
	for name, tc := range map[string]struct {
		purpose  mailer.SendPurpose
		category string // of the notification's type; empty is no notification
		required bool
		subless  bool
	}{
		"a send from before purposes":                 {},
		"one to an address alone":                     {subless: true},
		"an islem send":                               {purpose: islemSend()},
		"a notification of the announcements":         {category: "club.duyuru"},
		"one of them to an address alone":             {category: "club.duyuru", subless: true},
		"a required notification of theirs":           {category: "club.duyuru", required: true},
		"a notification with a category of its own":   {category: "events"},
		"a required one with a category of its own":   {category: "events", required: true},
		"a notification of its own, an address alone": {category: "events", subless: true},
	} {
		t.Run(name, func(t *testing.T) {
			w, core := sendAndNext(t, func(db *database.Store, m mailer.Transactional) {
				zeynep := uuid.New()
				r := mailer.RecipientInfo{FullName: "Zeynep", Email: "zeynep@example.com", Sub: &zeynep, UnsubscribeURL: personLink(zeynep.String())}
				if tc.subless {
					r.Sub = nil
				}
				task := enqueuePurposed(t, m, tc.purpose, r)
				if tc.category != "" {
					asNotification(t, db, task, tc.category, tc.required)
				}
				var named int
				if err := db.Conn.QueryRow(context.Background(), `SELECT count(category) FROM mail_tasks WHERE id = $1`, task).Scan(&named); err != nil || named != 0 {
					t.Fatalf("the send names a category (%v): this test is about those that do not", err)
				}
			})
			var taken []string
			for range 4 {
				taken = append(taken, w.turn(t)...)
			}
			slices.Sort(taken)
			if !slices.Equal(taken, []string{"uye@example.com", "zeynep@example.com"}) || len(core.calls()) != 1 {
				t.Errorf("taken %v, core asked %v; want both after one question", taken, core.calls())
			}
		})
	}
}
