package mailer_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
)

// The sends that wait in the bulk lane share it: each gives a row in turn.

// enqueueMany queues one send to n people of prefix's own.
func enqueueMany(t *testing.T, m mailer.Transactional, prefix string, n int) uuid.UUID {
	t.Helper()
	recipients := make([]mailer.RecipientInfo, n)
	for i := range recipients {
		recipients[i] = mailer.RecipientInfo{FullName: "Uye", Email: fmt.Sprintf("%s%04d@example.com", prefix, i)}
	}
	return enqueueTemplate(t, m, laneTemplate, mailer.SendPurpose{}, recipients...)
}

// takenOf counts rows by send.
func takenOf(rows []database.MailQueue) map[uuid.UUID]int {
	taken := map[uuid.UUID]int{}
	for _, row := range rows {
		taken[row.TaskID]++
	}
	return taken
}

// A send to 50 queued while one to 2,000 goes out takes half of the bulk lane's
// 17 mails a minute and ends within minutes, not after the large one; the large
// one goes on all along, and has the whole lane again afterwards. At the budget
// a turn takes a single row: the sends take turns from one take to the next.
func TestASmallSendDoesNotWaitForALargeOne(t *testing.T) {
	captureMailerLogs(t)
	db := laneQueue(t, 0)
	clock := newTestClock()
	m := budgeted(t, db, mailer.RateBudget{PerMinute: 25, PerDay: 9000}, clock, 3)
	const turnEvery = 3 * time.Second
	minute := func() map[uuid.UUID]int {
		taken := map[uuid.UUID]int{}
		for range time.Minute / turnEvery {
			for task, n := range takenOf(mailer.Turn(context.Background(), m)) {
				taken[task] += n
			}
			clock.advance(turnEvery)
		}
		return taken
	}

	large := enqueueMany(t, m, "buyuk", 2000)
	for range 3 {
		minute()
	}
	if alone := minute(); alone[large] < 15 {
		t.Fatalf("alone the large send took %d of the minute's 17", alone[large])
	}

	small := enqueueMany(t, m, "kucuk", 50)
	left, minutes := 50, 0
	for left > 0 {
		if minutes++; minutes > 8 {
			t.Fatalf("%d of the small send still wait after 8 minutes", left)
		}
		taken := minute()
		left -= taken[small]
		if left > 0 && (taken[large]-taken[small] > 1 || taken[small]-taken[large] > 1) {
			t.Errorf("in minute %d the large send took %d and the small one %d, want equal shares", minutes, taken[large], taken[small])
		}
	}
	t.Logf("the small send ended in minute %d", minutes)
	if alone := minute(); alone[large] < 15 {
		t.Errorf("after the small send the large one took %d of the minute's 17", alone[large])
	}
}

// A send alone has every row the lane may take.
func TestASendAloneHasTheWholeLane(t *testing.T) {
	captureMailerLogs(t)
	db := laneQueue(t, 0)
	m := budgeted(t, db, mailer.RateBudget{PerMinute: 25}, newTestClock(), 100)
	task := enqueueMany(t, m, "uye", 40)
	if taken := takenOf(mailer.Turn(context.Background(), m)); taken[task] != 17 {
		t.Errorf("the send alone took %d rows, want the minute's 17", taken[task])
	}
}

// An approved send to named people is one row a person in mail_tasks, written
// together: it has one share, not one a person.
func TestASendToNamedPeopleHasOneShare(t *testing.T) {
	captureMailerLogs(t)
	db := laneQueue(t, 0)
	m := budgeted(t, db, mailer.RateBudget{}, newTestClock(), 1)
	list := enqueueMany(t, m, "liste", 20)
	template := laneTemplate
	people := make([]database.CreateSingleMailTaskParams, 20)
	for i := range people {
		people[i] = database.CreateSingleMailTaskParams{SentBy: laneSender, TemplateID: &template, BodyVariables: []byte(`{}`),
			RecipientFullName: "Uye", RecipientEmail: fmt.Sprintf("kisi%02d@example.com", i)}
	}
	if _, err := m.EnqueuePeople(context.Background(), people, true, nil); err != nil {
		t.Fatal(err)
	}
	fromList := 0
	for range 20 {
		fromList += takenOf(mailer.Turn(context.Background(), m))[list]
	}
	if fromList != 10 {
		t.Errorf("of 20 rows the list gave %d, want half", fromList)
	}
}

// A new send before every turn, a row taken a turn: the send that waited first
// still gives rows, for those queued since its last wait for the next round.
func TestNewSendsDoNotStarveAWaitingOne(t *testing.T) {
	captureMailerLogs(t)
	db := laneQueue(t, 0)
	m := budgeted(t, db, mailer.RateBudget{}, newTestClock(), 1)
	waiting := enqueueMany(t, m, "bekleyen", 20)
	given := 0
	for i := range 40 {
		enqueueMany(t, m, fmt.Sprintf("yeni%02d-", i), 1)
		given += takenOf(mailer.Turn(context.Background(), m))[waiting]
	}
	if given < 5 {
		t.Errorf("in 40 turns the waiting send gave %d rows, want at least 5", given)
	}
}

// A send whose rows all wait for core does not hold up another that asks core
// nothing, a row taken a turn.
func TestASendThatWaitsForCoreDoesNotHoldUpAnother(t *testing.T) {
	manyWorlds(t, 40, 1, func(t *testing.T, w manyWorld) {
		w.down(true)
		recipients := make([]mailer.RecipientInfo, 5)
		for i := range recipients {
			recipients[i] = mailer.RecipientInfo{FullName: "Uye", Email: fmt.Sprintf("islem%d@example.com", i)}
		}
		task := enqueuePurposed(t, w.m, islemSend(), recipients...)
		mailed := 0
		for range 12 {
			for _, address := range w.turn(t) {
				if strings.HasPrefix(address, "islem") {
					mailed++
				}
			}
		}
		if mailed != 5 {
			t.Errorf("%d of the 5 of send %s mailed in 12 turns", mailed, task)
		}
	})
}
