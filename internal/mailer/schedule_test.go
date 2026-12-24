package mailer_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
)

// scheduleQueue is laneQueue whose template can be scheduled: it has a
// published version.
func scheduleQueue(t *testing.T, listSize int) *database.Store {
	t.Helper()
	db := laneQueue(t, listSize)
	if _, err := db.Conn.Exec(context.Background(), `
		WITH version AS (
		    INSERT INTO template_versions (template_id, seq, name, subject, html_source, main_mode, html_content, plain_text_content, author_kind, published_at)
		    SELECT id, 1, name, subject, html_content, 'html', html_content, plain_text_content, 'template_seed', now() FROM templates WHERE id = $1
		    RETURNING id, template_id)
		UPDATE templates t SET published_version_id = version.id FROM version WHERE t.id = version.template_id`, laneTemplate); err != nil {
		t.Fatal(err)
	}
	return db
}

func scheduleList(t *testing.T, db *database.Store, m mailer.Transactional, in time.Duration) uuid.UUID {
	t.Helper()
	list := laneList
	scheduled, err := m.Schedule(context.Background(), mailer.ScheduleParams{
		At: time.Now().Add(time.Hour), SentBy: laneSender, TemplateID: laneTemplate, MailListID: &list, InternalList: true, BodyVariables: []byte(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Conn.Exec(context.Background(), `UPDATE mail_tasks SET scheduled_at = now() + make_interval(secs => $2),
	                                                 schedule_due_at = now() + make_interval(secs => $2) WHERE id = $1`, scheduled.ID, in.Seconds()); err != nil {
		t.Fatal(err)
	}
	return scheduled.ID
}

func claimSchedule(t *testing.T, m mailer.Transactional) *mailer.ScheduleClaim {
	t.Helper()
	claim, err := m.ClaimSchedule(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return claim
}

func scheduleOf(t *testing.T, db *database.Store, task uuid.UUID) (state, failure string, attempts, rows int) {
	t.Helper()
	if err := db.Conn.QueryRow(context.Background(), `
		SELECT schedule_state, COALESCE(fire_error, ''), fire_attempts, (SELECT count(*) FROM mail_queue q WHERE q.task_id = t.id)
		FROM mail_tasks t WHERE id = $1`, task).Scan(&state, &failure, &attempts, &rows); err != nil {
		t.Fatal(err)
	}
	return state, failure, attempts, rows
}

// A process that dies firing a send keeps it only for the lease; then another
// fires it. The first one, only slow after all, writes nothing once its lease
// is over: neither its rows, nor a failure over the other's success.
func TestASendOfADeadProcessGoesOutOnceTheLeaseIsOver(t *testing.T) {
	captureMailerLogs(t)
	db := scheduleQueue(t, 3)
	ctx := context.Background()
	slow, other := mailer.NewMailer(db, mailer.SMTPConfig{}, mailer.SenderOn), mailer.NewMailer(db, mailer.SMTPConfig{}, mailer.SenderOn)
	task := scheduleList(t, db, slow, -time.Second)

	stale := claimSchedule(t, slow)
	if stale == nil || stale.ID != task || stale.Attempt != 1 || stale.TooLate {
		t.Fatalf("the first claim is %+v", stale)
	}
	if claim := claimSchedule(t, other); claim != nil {
		t.Fatalf("another process took a send whose lease runs: %+v", claim)
	}
	// Not even the process that holds it takes it a second time.
	if claim := claimSchedule(t, slow); claim != nil {
		t.Fatalf("the same process took it twice: %+v", claim)
	}
	if _, err := db.Conn.Exec(ctx, `UPDATE mail_tasks SET schedule_due_at = now() WHERE id = $1`, task); err != nil {
		t.Fatal(err)
	}
	claim := claimSchedule(t, other)
	if claim == nil || claim.Attempt != 2 {
		t.Fatalf("after the lease the other process claims %+v, want attempt 2", claim)
	}

	// The slow one comes back while the other holds the send, and after it went.
	comesBack := func(when string) {
		t.Helper()
		if err := slow.FireSchedule(ctx, stale, true, nil); !errors.Is(err, mailer.ErrScheduleLost) {
			t.Errorf("%s: the slow process fired: %v", when, err)
		}
		if _, err := slow.FailSchedule(ctx, stale, &mailer.ScheduleFailure{Code: mailer.FireInternalError}); !errors.Is(err, mailer.ErrScheduleLost) {
			t.Errorf("%s: the slow process put it back: %v", when, err)
		}
		if _, err := slow.FailSchedule(ctx, stale, &mailer.ScheduleFailure{Code: mailer.FireAudienceEmpty, Final: true}); !errors.Is(err, mailer.ErrScheduleLost) {
			t.Errorf("%s: the slow process gave it up: %v", when, err)
		}
		if err := slow.ReleaseSchedule(ctx, stale); !errors.Is(err, mailer.ErrScheduleLost) {
			t.Errorf("%s: the slow process released it: %v", when, err)
		}
	}
	comesBack("while the other fires")
	if err := other.FireSchedule(ctx, claim, true, nil); err != nil {
		t.Fatal(err)
	}
	comesBack("after the other fired")
	// The other's answer was lost on the way (a commit cut off): it tries again.
	if err := other.FireSchedule(ctx, claim, true, nil); !errors.Is(err, mailer.ErrScheduleLost) {
		t.Errorf("a fired send fired again: %v", err)
	}
	if state, failure, attempts, rows := scheduleOf(t, db, task); state != "fired" || failure != "" || attempts != 2 || rows != 3 {
		t.Errorf("the send is %s (%s) after %d attempts with %d rows, want fired after 2 with 3", state, failure, attempts, rows)
	}
}

// The rows and "fired" are one: when the last write of the transaction fails,
// no row is left, and the next attempt writes each once.
func TestAScheduledSendCutOffHalfwayLeavesNoRow(t *testing.T) {
	captureMailerLogs(t)
	db := scheduleQueue(t, 5)
	ctx := context.Background()
	m := mailer.NewMailer(db, mailer.SMTPConfig{}, mailer.SenderOn)
	task := scheduleList(t, db, m, -time.Second)
	if _, err := db.Conn.Exec(ctx, `ALTER TABLE mail_engine_events ADD CONSTRAINT refused CHECK (kind <> 'schedule_fired')`); err != nil {
		t.Fatal(err)
	}
	claim := claimSchedule(t, m)
	err := m.FireSchedule(ctx, claim, true, nil)
	var failure *mailer.ScheduleFailure
	if !errors.As(err, &failure) || failure.Code != mailer.FireInternalError || failure.Final {
		t.Fatalf("the cut off attempt answered %v", err)
	}
	if state, _, _, rows := scheduleOf(t, db, task); state != "firing" || rows != 0 {
		t.Fatalf("the cut off attempt left the send %s with %d rows", state, rows)
	}
	if outcome, err := m.FailSchedule(ctx, claim, failure); err != nil || outcome.GivenUp {
		t.Fatalf("the failure was recorded as %+v, %v", outcome, err)
	}
	if _, err := db.Conn.Exec(ctx, `ALTER TABLE mail_engine_events DROP CONSTRAINT refused`); err != nil {
		t.Fatal(err)
	}
	if claim := claimSchedule(t, m); claim != nil {
		t.Fatalf("the send was taken again at once: %+v", claim)
	}
	if _, err := db.Conn.Exec(ctx, `UPDATE mail_tasks SET schedule_due_at = now() WHERE id = $1`, task); err != nil {
		t.Fatal(err)
	}
	if err := m.FireSchedule(ctx, claimSchedule(t, m), true, nil); err != nil {
		t.Fatal(err)
	}
	if state, failure, attempts, rows := scheduleOf(t, db, task); state != "fired" || failure != "" || attempts != 2 || rows != 5 {
		t.Errorf("the send is %s (%s) after %d attempts with %d rows, want fired after 2 with 5", state, failure, attempts, rows)
	}
}

// A process whose clock is hours off fires nothing early or late: what is due
// is the database's to say. The engine's state and metrics count what waits.
func TestAProcessWithAWrongClockFiresOnTime(t *testing.T) {
	captureMailerLogs(t)
	db := scheduleQueue(t, 2)
	ahead, behind := mailer.NewMailer(db, mailer.SMTPConfig{}, mailer.SenderOn), mailer.NewMailer(db, mailer.SMTPConfig{}, mailer.SenderOn)
	mailer.SetClock(ahead, func() time.Time { return time.Now().Add(6 * time.Hour) })
	mailer.SetClock(behind, func() time.Time { return time.Now().Add(-6 * time.Hour) })

	later := scheduleList(t, db, ahead, time.Hour)
	if claim := claimSchedule(t, ahead); claim != nil {
		t.Fatalf("a process 6 hours ahead took a send an hour early: %+v", claim)
	}
	due := scheduleList(t, db, ahead, -time.Second)
	state := engineStateOf(t, ahead)
	if s := state.Schedules; s.Waiting != 2 || s.Firing != 0 || s.Due != 1 || s.NextWeek != 2 || s.Next == nil || time.Until(*s.Next) > 0 {
		t.Errorf("the engine counts %+v, want 2 waiting, 1 of them due", state.Schedules)
	}
	claim := claimSchedule(t, behind)
	if claim == nil || claim.ID != due {
		t.Fatalf("a process 6 hours behind took %+v, want the send that is due", claim)
	}

	// It stays overdue while a process holds it and while it waits for its
	// next attempt: whoever watches the count sees Keycloak or core keep it.
	overdue := func(when string, waiting, firing int64) {
		t.Helper()
		mailer.ForgetEngineState(ahead)
		if s := engineStateOf(t, ahead).Schedules; s.Waiting != waiting || s.Firing != firing || s.Due != 1 || s.Next == nil || time.Until(*s.Next) <= 0 {
			t.Errorf("%s the engine counts %+v, want 1 overdue and the next one later", when, s)
		}
	}
	overdue("while it goes out", 1, 1)
	if outcome, err := behind.FailSchedule(context.Background(), claim, &mailer.ScheduleFailure{Code: mailer.FireKeycloakUnavailable}); err != nil || outcome.GivenUp {
		t.Fatalf("%+v, %v", outcome, err)
	}
	overdue("while it waits for another attempt", 2, 0)
	if _, err := db.Conn.Exec(context.Background(), `UPDATE mail_tasks SET schedule_due_at = now() WHERE id = $1`, due); err != nil {
		t.Fatal(err)
	}
	if claim = claimSchedule(t, behind); claim == nil || claim.ID != due {
		t.Fatalf("a process 6 hours behind took %+v again, want the send that is due", claim)
	}
	if outcome, err := behind.FailSchedule(context.Background(), claim, &mailer.ScheduleFailure{Code: mailer.FireAudienceEmpty, Final: true}); err != nil || !outcome.GivenUp {
		t.Fatalf("%+v, %v", outcome, err)
	}
	if state, _, _, rows := scheduleOf(t, db, later); state != "scheduled" || rows != 0 {
		t.Errorf("the later send is %s with %d rows", state, rows)
	}
	mailer.ForgetEngineState(behind)
	metrics := behind.Prometheus()
	hasLines(t, metrics,
		"skynotify_schedule_fire_failures_total 1",
		`skynotify_schedules{state="scheduled"} 1`,
		`skynotify_schedules{state="firing"} 0`,
		"skynotify_schedules_due 0",
	)
	if strings.Contains(metrics, due.String()) {
		t.Error("the metrics name a send")
	}
}
