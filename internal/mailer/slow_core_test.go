package mailer_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
)

// answersAtMost makes core answer no question about more than n recipients.
func (w manyWorld) answersAtMost(n int) {
	w.verdicts.set(func(f *fakeVerdicts) { f.atMost = n })
	w.consents.set(func(f *fakeConsents) { f.atMost = n })
}

// later lets after pass, for the queue as for the gates: a row put back is due
// when its time comes, not at the next turn.
func (w manyWorld) later(t *testing.T, after time.Duration) {
	t.Helper()
	if _, err := w.db.Conn.Exec(context.Background(),
		`UPDATE mail_queue SET next_attempt_at = next_attempt_at - $1 * INTERVAL '1 millisecond' WHERE status = 'pending'`, int(after/time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	w.clock.advance(after)
}

// askedInVain lets past go by while core fails, a question every twenty minutes,
// as the rows' backoff has it: turn takes the rows, all due.
func askedInVain(t *testing.T, db *database.Store, clock *handClock, past time.Duration, turn func()) {
	t.Helper()
	const every = 20 * time.Minute
	for range past / every {
		clock.advance(every)
		if _, err := db.Conn.Exec(context.Background(),
			`UPDATE mail_queue SET next_attempt_at = NOW() WHERE status = 'pending'`); err != nil {
			t.Fatal(err)
		}
		turn()
	}
}

// timedTurn is one turn of the rows due now, and the questions it began.
func (w manyWorld) timedTurn() []database.MailQueue {
	taken := mailer.Turn(context.Background(), w.m)
	mailer.WaitConsentFetches(w.m)
	mailer.WaitPreferenceFetches(w.m)
	return taken
}

// Core answers no question about more than a hundred: a send to 300, ten a turn
// every ten seconds, with a small send behind it, goes to everyone in not much
// longer than its turns take, and core is seldom asked what it cannot answer.
func TestASlowCoreDoesNotStretchASend(t *testing.T) {
	const people, behind, atMost, perTurn = 300, 20, 100, 10
	manyWorlds(t, people, perTurn, func(t *testing.T, w manyWorld) {
		mailer.SetPreferenceTiming(w.m, time.Minute, 2*time.Second, 30*time.Second, time.Second, w.clock.now)
		mailer.SetConsentTiming(w.m, time.Minute, 2*time.Second, 30*time.Second, time.Second, w.clock.now)
		w.answersAtMost(atMost)
		small := w
		recipients := make([]mailer.RecipientInfo, behind)
		for i := range recipients {
			address := fmt.Sprintf("arkada%02d@example.com", i)
			w.verdicts.set(func(f *fakeVerdicts) { f.accounts[address] = uuid.NewString() })
			w.consents.set(func(f *fakeConsents) { f.accounts[address], f.members[address] = true, true })
			recipients[i] = mailer.RecipientInfo{FullName: "Uye", Email: address}
		}
		if strings.HasSuffix(t.Name(), "/the_preference") {
			small.task = enqueuePurposed(t, w.m, duyuruSend(true), recipients...)
		} else {
			small.task = enqueueToForm(t, w.db, w.m, initialTemplate, duyuruSend(true), recipients...)
		}
		w.later(t, time.Minute)

		gates := 1
		if strings.HasSuffix(t.Name(), "/both") {
			gates = 2
		}
		mailed := map[uuid.UUID][]string{}
		turns := 0
		for most := 100 * gates; len(w.pending(t))+len(small.pending(t)) > 0; turns++ {
			if turns == most {
				t.Fatalf("after %d turns %d and %d still wait, core asked about %v", turns, len(w.pending(t)), len(small.pending(t)), w.asked())
			}
			for _, row := range w.timedTurn() {
				mailed[row.TaskID] = append(mailed[row.TaskID], row.RecipientEmail)
			}
			w.later(t, 10*time.Second)
		}
		for _, addresses := range mailed {
			slices.Sort(addresses)
		}
		expectEveryoneOnce(t, mailed[w.task], people)
		expectEveryoneOnce(t, mailed[small.task], behind)
		tooMany := 0
		for _, n := range w.asked() {
			if n > atMost {
				tooMany++
			}
		}
		t.Logf("%d turns, core asked about %v", turns, w.asked())
		if tooMany > 5*gates {
			t.Errorf("%d of core's questions named more than it answers (%v), want few", tooMany, w.asked())
		}
	})
}

// A question cut after core failed leaves out rows that wait, never the closed
// addresses: until whose they are is known no row of the send goes.
func TestACutQuestionKeepsTheClosedAddresses(t *testing.T) {
	const people, atMost = 60, 20
	closed := []string{"kapali0@example.com", "kapali1@example.com", "kapali2@example.com", "kapali3@example.com", "kapali4@example.com"}
	manyWorlds(t, people, 40, func(t *testing.T, w manyWorld) {
		for _, address := range closed {
			if _, err := w.db.Conn.Exec(context.Background(),
				`INSERT INTO mail_unsubscribes (address, stream, source) VALUES ($1, 'duyuru', 'link')`, address); err != nil {
				t.Fatal(err)
			}
		}
		w.answersAtMost(atMost)
		consented, preferred := len(w.consents.calls()), len(w.verdicts.calls())
		w.finish(t, 10*time.Second, 200)
		answered := 0
		for _, calls := range [][]string{w.consents.calls()[consented:], w.verdicts.calls()[preferred:]} {
			// A question that names no address (an audience) is not one of these.
			first := slices.IndexFunc(calls, func(call string) bool {
				return strings.Contains(call, "@") && strings.Count(call, ",") < atMost
			})
			if first < 0 {
				continue // this world's gate is off
			}
			answered++
			for _, address := range closed {
				if !strings.Contains(calls[first], address) {
					t.Errorf("the first question core answered leaves out %s", address)
				}
			}
		}
		if answered == 0 {
			t.Error("core answered nothing")
		}
	})
}

// A send that waited two days for another reason (its budget, a pause) is not
// given up at core's first failure: the 48 hours are core's.
func TestAnOldSendOutlivesAShortFailureOfCore(t *testing.T) {
	const people = 20
	manyWorlds(t, people, 10, func(t *testing.T, w manyWorld) {
		if _, err := w.db.Conn.Exec(context.Background(), `UPDATE mail_queue SET created_at = NOW() - INTERVAL '49 hours'`); err != nil {
			t.Fatal(err)
		}
		w.down(true)
		for range 4 {
			w.turn(t)
			w.clock.advance(5 * time.Second)
		}
		// As long as for a row queued just now, not by its two days.
		var late int
		if err := w.db.Conn.QueryRow(context.Background(),
			`SELECT count(*) FROM mail_queue WHERE next_attempt_at > NOW() + INTERVAL '61 seconds'`).Scan(&late); err != nil || late != 0 {
			t.Errorf("%d rows wait longer than a minute (%v)", late, err)
		}
		if waiting := w.pending(t); len(waiting) != people {
			t.Errorf("%d wait, want all %d", len(waiting), people)
		}
		w.down(false)
		w.clock.advance(30 * time.Second)
		expectEveryoneOnce(t, w.finish(t, time.Second, 60), people)
	})
}

// Core failing for 48 hours closes the rows that waited as long, undecided; one
// queued meanwhile waits on.
func TestOnlyRowsThatWaitedTwoDaysOfFailureAreClosed(t *testing.T) {
	const people = 2
	manyWorlds(t, people, 10, func(t *testing.T, w manyWorld) {
		w.down(true)
		again := func() { // asked again, in vain, and decided
			w.turn(t)
			w.turn(t)
		}
		again()
		askedInVain(t, w.db, w.clock, 47*time.Hour, again)
		if waiting := w.pending(t); len(waiting) != people {
			t.Errorf("%d wait after 47 hours, want both", len(waiting))
		}
		old, young := manyAddress(0), manyAddress(1)
		if _, err := w.db.Conn.Exec(context.Background(),
			`UPDATE mail_queue SET created_at = $1 WHERE recipient_email = $2`, w.clock.now(), young); err != nil {
			t.Fatal(err)
		}
		askedInVain(t, w.db, w.clock, 2*time.Hour, again)
		if got := rowTo(t, w.db, w.task, old); got.status != "failed" || !strings.HasSuffix(got.error, ": unavailable") || got.attempts != 0 {
			t.Errorf("the old row %+v, want it closed, undecided", got)
		}
		if got := rowTo(t, w.db, w.task, young); got.status != "pending" {
			t.Errorf("the young row %+v, want it waiting", got)
		}
	})
}

// A failure of core days ago does not count when none was asked since (the send
// was paused): the 48 hours begin again with the next failure.
func TestAFailureDaysAgoIsNotCoreFailingSince(t *testing.T) {
	const people = 4
	manyWorlds(t, people, 10, func(t *testing.T, w manyWorld) {
		w.down(true)
		w.turn(t)
		w.clock.advance(72 * time.Hour)
		for range 3 {
			w.turn(t)
		}
		if waiting := w.pending(t); len(waiting) != people {
			t.Errorf("%d wait after core failed twice in three days, want all %d", len(waiting), people)
		}
	})
}

// However long core fails, a question names as many as a few turns take: fewer
// would grow old before their rows come back.
func TestAQuestionIsNeverCutToAFew(t *testing.T) {
	manyWorlds(t, 40, 10, func(t *testing.T, w manyWorld) {
		w.answersAtMost(5)
		for range 8 {
			w.turn(t)
			w.clock.advance(30 * time.Second)
		}
		if asked := w.asked(); len(asked) < 6 || slices.Min(asked) != 10 {
			t.Errorf("core asked about %v, want ten at least", asked)
		}
	})
}

// The next rows asked about are those the lane takes next, in its order: the
// sends in turn, from wherever the turn stands and however many rows a take
// has, also among the rows of a send, all due at one instant.
func TestTheNextRowsAreReadInTheOrderTheLaneTakesThem(t *testing.T) {
	manyWorlds(t, 40, 10, func(t *testing.T, w manyWorld) {
		ctx := context.Background()
		if _, err := w.db.Conn.Exec(ctx, `UPDATE mail_queue SET next_attempt_at = NOW() - INTERVAL '1 hour' WHERE recipient_email > $1`, manyAddress(19)); err != nil {
			t.Fatal(err)
		}
		// Two more sends behind it, of the same purpose, so both gates read them.
		for _, n := range []int{3, 12} {
			recipients := make([]mailer.RecipientInfo, n)
			for i := range recipients {
				address := fmt.Sprintf("oteki%d-%02d@example.com", n, i)
				w.verdicts.set(func(f *fakeVerdicts) { f.accounts[address] = uuid.NewString() })
				recipients[i] = mailer.RecipientInfo{FullName: "Uye", Email: address}
			}
			enqueuePurposed(t, w.m, duyuruSend(true), recipients...)
		}
		foreseen := func(after time.Time) (byPreference, byConsent []uuid.UUID) {
			preferences, err := w.db.GetPreferenceGateNextRows(ctx, database.GetPreferenceGateNextRowsParams{After: after, MaxRows: 100})
			if err != nil {
				t.Fatal(err)
			}
			consents, err := w.db.GetConsentGateNextRows(ctx, database.GetConsentGateNextRowsParams{After: after, MaxRows: 100})
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range preferences {
				byPreference = append(byPreference, row.ID)
			}
			for _, row := range consents {
				byConsent = append(byConsent, row.ID)
			}
			return byPreference, byConsent
		}
		var after time.Time
		byPreference, byConsent := foreseen(after)
		var taken []uuid.UUID
		for _, size := range []int{1, 1, 2, 3, 1, 5, 10, 10, 10, 10, 10} {
			// Foreseen from here, too: the turn stands where the last take ended.
			fromHere, _ := foreseen(after)
			rows, err := w.db.ProcessBulkQueueItems(ctx, database.ProcessBulkQueueItemsParams{ClaimedBy: "sira", After: after, MaxRows: size})
			if err != nil {
				t.Fatal(err)
			}
			slices.SortFunc(rows, func(a, b database.ProcessBulkQueueItemsRow) int { return int(a.Place - b.Place) })
			ids := make([]uuid.UUID, 0, len(rows))
			for _, row := range rows {
				ids, after = append(ids, row.MailQueue.ID), row.SendCreatedAt
			}
			if len(ids) > len(fromHere) || !slices.Equal(ids, fromHere[:len(ids)]) {
				t.Errorf("a take of %d gave %v, foreseen %v", size, ids, fromHere)
			}
			taken = append(taken, ids...)
		}
		if len(taken) != 55 || !slices.Equal(byPreference, taken) || !slices.Equal(byConsent, taken) {
			t.Errorf("read in another order than taken:\n%v\n%v\n%v", byPreference, byConsent, taken)
		}
	})
}
