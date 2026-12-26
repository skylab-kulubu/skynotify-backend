package mailer_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
)

// expectPanicLogged says each panic was logged with its stack, and never with
// its value, which may name a person.
func expectPanicLogged(t *testing.T, logs *mailerLogs, row string) {
	t.Helper()
	logged := 0
	for _, line := range logs.lines(t) {
		if line["event"] != "mailer_panic" {
			continue
		}
		logged++
		if stack, _ := line["stack"].(string); !strings.Contains(stack, "goroutine") {
			t.Errorf("the panic is logged without its stack: %v", line)
		}
		if row != "" && line["job_id"] != row {
			t.Errorf("the panic names the row %v, want %s", line["job_id"], row)
		}
	}
	if logged == 0 {
		t.Error("the panic is not logged")
	}
	logs.mu.Lock()
	defer logs.mu.Unlock()
	if written := logs.buf.String(); strings.Contains(written, "no rule for") || strings.Contains(written, "@example.com") {
		t.Error("the log has the panic's value")
	}
}

// panickingSend queues two rows of priority, the first of which panics as it is
// sent, and lets two workers send: the other row goes, and the panic's row is
// returned.
func panickingSend(t *testing.T, priority mailer.Priority) (*database.Store, mailer.Transactional, uuid.UUID, func() int) {
	t.Helper()
	db, ids := pendingQueue(t, 2)
	if _, err := db.Conn.Exec(context.Background(), `UPDATE mail_queue SET priority = $1`, int16(priority)); err != nil {
		t.Fatal(err)
	}
	sent := newRelay()
	tried := make(chan struct{}, 10)
	m := mailer.NewMailer(db, startFakeSMTP(t).config(), mailer.SenderOn)
	deliver := sent.deliverAfter("worker", 0)
	mailer.SetDeliver(m, func(ctx context.Context, job database.MailQueue) error {
		if job.ID == ids[0] {
			tried <- struct{}{}
			panic("no rule for " + job.RecipientEmail)
		}
		return deliver(ctx, job)
	})
	startMailer(t, m, 1) // the one worker lives on
	m.Wake()
	waitFor(t, "the other row to be sent and the panic's outcome", 10*time.Second, func() bool {
		rows := leaseRows(t, db)
		return rows[ids[1]].Status == "sent" && rows[ids[0]].Status != "processing" && rows[ids[0]].Attempts > 0
	})
	return db, m, ids[0], func() int { return len(tried) }
}

// A panic while a system row is sent is a failed attempt like any other: a login
// code is tried again.
func TestAPanicInASystemRowsSendIsTriedAgain(t *testing.T) {
	logs := captureMailerLogs(t)
	db, _, id, tried := panickingSend(t, mailer.PrioritySystem)
	var status, failure string
	var later bool
	if err := db.Conn.QueryRow(context.Background(),
		`SELECT status::text, error, next_attempt_at > NOW() + INTERVAL '10 seconds' FROM mail_queue WHERE id = $1`, id).Scan(&status, &failure, &later); err != nil {
		t.Fatal(err)
	}
	if status != "pending" || failure != "send failed: internal error" || !later || tried() != 1 {
		t.Errorf("%s %q, due later %v, tried %d times; want it to wait for its second attempt", status, failure, later, tried())
	}
	expectPanicLogged(t, logs, id.String())
}

// A bulk row whose send panicked may have reached the relay: it is written
// failed, uncertain, and not sent again on its own.
func TestAPanicInABulkRowsSendIsNotTriedAgain(t *testing.T) {
	logs := captureMailerLogs(t)
	db, m, id, tried := panickingSend(t, mailer.PriorityBulk)
	m.Wake()
	time.Sleep(300 * time.Millisecond)
	var status, failure, class string
	if err := db.Conn.QueryRow(context.Background(),
		`SELECT status::text, error, failure_class FROM mail_queue WHERE id = $1`, id).Scan(&status, &failure, &class); err != nil {
		t.Fatal(err)
	}
	if status != "failed" || failure != "send failed: internal error" || class != "uncertain" || tried() != 1 {
		t.Errorf("%s %q %s, tried %d times; want failed at once, uncertain", status, failure, class, tried())
	}
	expectPanicLogged(t, logs, id.String())
	hasLines(t, m.Prometheus(), `skynotify_panics_total{during="send"} 1`, `skynotify_panics_total{during="bulk_take"} 0`,
		`skynotify_send_failures_total{lane="bulk",class="uncertain"} 1`)
	if state := engineStateOf(t, m); state.Last24Hours.Uncertain != 1 {
		t.Errorf("%d uncertain rows in the last 24 hours, want this one", state.Last24Hours.Uncertain)
	}
}

// A panic while the bulk rows are taken takes none and gives back the database
// lock it held; the system lane's rows go meanwhile.
func TestAPanicInTheBulkTakeLeavesTheSystemLane(t *testing.T) {
	for name, tc := range map[string]struct {
		option mailer.Option
		// system: a system row waits too (a budget counts it by the same clock).
		system bool
	}{
		"without a budget": {mailer.WithBulkGuard(mailer.BulkGuard{ThrottlePause: time.Minute}), true},
		"with a budget":    {mailer.WithRateBudget(mailer.RateBudget{PerMinute: 100}), false},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureMailerLogs(t)
			db, ids := pendingQueue(t, 1)
			bulk := ids[0]
			if _, err := db.Conn.Exec(context.Background(), `UPDATE mail_queue SET priority = 0`); err != nil {
				t.Fatal(err)
			}
			var system []uuid.UUID
			if tc.system {
				var id uuid.UUID
				if err := db.Conn.QueryRow(context.Background(), `
					INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, priority, next_attempt_at)
					SELECT task_id, recipient_full_name, recipient_email, subject, body, 1, next_attempt_at FROM mail_queue RETURNING id`).Scan(&id); err != nil {
					t.Fatal(err)
				}
				system = append(system, id)
			}
			m := mailer.NewMailer(db, startFakeSMTP(t).config(), mailer.SenderOn, tc.option)
			mailer.PrepareTurns(m, 4)
			mailer.SetClock(m, func() time.Time { panic("no rule for uye@example.com") })
			var taken []uuid.UUID
			for range 2 {
				for _, row := range mailer.Turn(context.Background(), m) {
					taken = append(taken, row.ID)
				}
			}
			if !slices.Equal(taken, system) {
				t.Errorf("taken %v while the bulk take panics, want the system lane's %v", taken, system)
			}
			if row := leaseRows(t, db)[bulk]; row.Status != "pending" || row.ClaimedBy != "" {
				t.Errorf("the bulk row %+v, want it back in the queue", row)
			}
			expectPanicLogged(t, logs, "")
			mailer.SetClock(m, nil)
			if rows := mailer.Turn(context.Background(), m); len(rows) != 1 || rows[0].ID != bulk {
				t.Errorf("taken %d after the panics, want the bulk row", len(rows))
			}
		})
	}
}

// A panic while core is asked counts as core failing: its breaker opens, the
// rows wait, and the next question, smaller, goes out half a minute later.
func TestAPanicWhileCoreIsAskedIsAFailureOfCore(t *testing.T) {
	const people = 300
	manyWorlds(t, people, 100, func(t *testing.T, w manyWorld) {
		w.panics(true)
		for range 3 {
			if mailed := w.turn(t); len(mailed) != 0 {
				t.Errorf("mailed %d while core said nothing", len(mailed))
			}
		}
		if asked, waiting := w.asked(), w.pending(t); len(asked) != 1 || len(waiting) != people {
			t.Errorf("core asked %d times and %d wait, want one question and all waiting", len(asked), len(waiting))
		}
		expectPanicLogged(t, w.logs, "")
		w.panics(false)
		w.clock.advance(30 * time.Second)
		expectEveryoneOnce(t, w.finish(t, time.Second, 60), people)
		if asked := w.asked(); slices.Min(asked) >= people {
			t.Errorf("core asked about %v, want fewer after the panic", asked)
		}
	})
}

// aPoisonRow is a send to 21 of whom one row makes the gates panic wherever they
// read it: the row is due from after the others. The other twenty are mailed,
// each once: soon, but for the one taken along with it, a quarter of an hour
// later. The poison row waits, and none is closed for it.
func aPoisonRow(t *testing.T, from time.Duration, taken bool) {
	const healthy = 20
	manyWorlds(t, healthy+1, 4, func(t *testing.T, w manyWorld) {
		mailer.SetPreferenceTiming(w.m, time.Minute, 2*time.Second, 30*time.Second, time.Second, w.clock.now)
		mailer.SetConsentTiming(w.m, time.Minute, 2*time.Second, 30*time.Second, time.Second, w.clock.now)
		w.later(t, time.Second)
		var poison uuid.UUID
		if err := w.db.Conn.QueryRow(context.Background(), `
			UPDATE mail_queue SET next_attempt_at = next_attempt_at + $1 * INTERVAL '1 millisecond' WHERE recipient_email = $2 RETURNING id`,
			int(from/time.Millisecond), manyAddress(healthy)).Scan(&poison); err != nil {
			t.Fatal(err)
		}
		mailer.SetRowCheck(w.m, func(id uuid.UUID) {
			if id == poison {
				panic("no rule for " + manyAddress(healthy))
			}
		})
		var mailed []string
		// Twenty minutes: the poison row comes back once, and is put off again.
		for turn := range 120 {
			if turn == 40 && len(mailed) < healthy-1 {
				t.Errorf("%d mailed in the first minutes, want all but the row taken with the poison one", len(mailed))
			}
			for _, row := range w.timedTurn() {
				mailed = append(mailed, row.RecipientEmail)
			}
			w.later(t, 10*time.Second)
		}
		slices.Sort(mailed)
		expectEveryoneOnce(t, mailed, healthy)
		if waiting := w.pending(t); !slices.Equal(waiting, []string{manyAddress(healthy)}) {
			t.Errorf("%v wait, want the poison row alone", waiting)
		}
		var closed int
		if err := w.db.Conn.QueryRow(context.Background(), `SELECT count(*) FROM mail_queue WHERE status = 'failed'`).Scan(&closed); err != nil || closed != 0 {
			t.Errorf("%d rows closed (%v), want none", closed, err)
		}
		expectPanicLogged(t, w.logs, "")
		w.logs.mu.Lock()
		defer w.logs.mu.Unlock()
		if !strings.Contains(w.logs.buf.String(), poison.String()) {
			t.Error("the log does not name the poison row")
		}
		during := `skynotify_panics_total{during="next_rows"} 0`
		if taken {
			during = `skynotify_panics_total{during="bulk_take"} 0`
		}
		if strings.Contains(w.m.Prometheus(), during) {
			t.Errorf("not counted: %s", during)
		}
	})
}

// A row that makes the bulk take panic does not stand at the head of the lane.
func TestARowThatCannotBeTakenHoldsNobodyBack(t *testing.T) { aPoisonRow(t, -time.Minute, true) }

// Nor does it keep core from being asked about the others while it is only next.
func TestARowThatCannotBeAskedAboutHoldsNobodyBack(t *testing.T) {
	aPoisonRow(t, 50*time.Second, false)
}
