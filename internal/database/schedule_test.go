package database

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/tracking"
)

// A scheduled send (docs/zamanlanmis-gonderim.md) waits up to 30 days with no
// queue row. Whatever empties, closes or erases sends by their age or their
// rows must neither touch it meanwhile nor forget it afterwards.

// schedule makes a seeded send one that was scheduled: state, and how long ago
// its time was (negative: still to come). open and firing sends get what the
// table's checks ask of them.
func schedule(t *testing.T, db *Store, task uuid.UUID, state string, ago time.Duration) {
	t.Helper()
	if _, err := db.Conn.Exec(context.Background(), `
		UPDATE mail_tasks
		SET schedule_state = $2, scheduled_at = now() - $3::interval,
		    schedule_due_at = CASE WHEN $2 IN ('scheduled', 'firing') THEN now() - $3::interval END,
		    schedule_claimed_by = CASE WHEN $2 = 'firing' THEN 'replica' END,
		    schedule_claimed_at = CASE WHEN $2 = 'firing' THEN now() END,
		    fired_at = CASE WHEN $2 = 'fired' THEN now() - $3::interval END,
		    cancelled_at = CASE WHEN $2 = 'cancelled' THEN now() - $3::interval END
		WHERE id = $1`, task, state, ago.String()); err != nil {
		t.Fatal(err)
	}
}

func TestTheContentSweepLeavesAScheduledSendUntilItIsOver(t *testing.T) {
	db := lifecycleStore(t)
	ctx := context.Background()
	day := 24 * time.Hour
	scheduled := func(state string, ago time.Duration, statuses ...string) uuid.UUID {
		task := seedSweepSend(t, db, sweepSend{age: 29 * day, statuses: statuses})
		schedule(t, db, task, state, ago)
		return task
	}
	// A retention of 7 days, sends scheduled 29 days ago.
	kept := map[string]uuid.UUID{
		"waiting for its time":           scheduled("scheduled", -day),
		"waiting past its time":          scheduled("scheduled", 8*day),
		"going out now":                  scheduled("firing", 8*day),
		"gone out 6 days ago":            scheduled("fired", 6*day, "sent"),
		"given up 6 days after its time": scheduled("fire_failed", 6*day),
		"cancelled 6 days ago":           scheduled("cancelled", 6*day),
	}
	emptied := map[string]uuid.UUID{
		"gone out 8 days ago":            scheduled("fired", 8*day, "sent"),
		"given up 8 days after its time": scheduled("fire_failed", 8*day),
		"cancelled 8 days ago":           scheduled("cancelled", 8*day),
		"sent at once":                   seedSweepSend(t, db, sweepSend{age: 8 * day, statuses: []string{"sent"}}),
	}
	if _, err := db.Conn.Exec(ctx, `UPDATE mail_tasks SET schedule_recipient_name = 'Ayşe', schedule_recipient_email = 'ayse@example.com'
	                                WHERE schedule_state IN ('scheduled', 'fire_failed')`); err != nil {
		t.Fatal(err)
	}
	if sends, _, err := db.ClearMailContent(ctx, 7, 100); err != nil || sends != len(emptied) {
		t.Fatalf("swept %d sends (%v), want %d", sends, err, len(emptied))
	}
	for name, task := range kept {
		if state := sweptStateOf(t, db, task); state.cleared || state.variables == "{}" {
			t.Errorf("%s: %+v, want kept", name, state)
		}
	}
	for name, task := range emptied {
		if state := sweptStateOf(t, db, task); !state.cleared || state.variables != "{}" || state.content != 0 {
			t.Errorf("%s: %+v, want emptied", name, state)
		}
	}
	if n := queryCount(t, db, `SELECT count(*) FROM mail_tasks WHERE content_cleared_at IS NOT NULL AND schedule_recipient_email IS NOT NULL`); n != 0 {
		t.Errorf("%d emptied sends still name whom they were for", n)
	}
	if n := queryCount(t, db, `SELECT count(*) FROM mail_tasks WHERE content_cleared_at IS NULL AND schedule_recipient_email IS NOT NULL`); n != 3 {
		t.Errorf("%d kept sends name whom they are for, want 3", n)
	}
}

// Sensitive variables go a few days after a send, tracking closes when no mail
// is within its window: neither is due for a send that has not gone out.
func TestRetentionLeavesAScheduledSendUntilItIsOver(t *testing.T) {
	db := lifecycleStore(t)
	ctx := context.Background()
	day := 24 * time.Hour
	yes := true
	send := func(state string, ago time.Duration, statuses ...string) uuid.UUID {
		task := seedSweepSend(t, db, sweepSend{sensitive: &yes, age: 200 * day, statuses: statuses})
		schedule(t, db, task, state, ago)
		return task
	}
	waiting, firing := send("scheduled", -day), send("firing", time.Minute)
	fresh := send("fired", time.Hour, "sent")
	old := send("fired", 199*day, "sent")
	given := send("fire_failed", 199*day)
	if _, err := db.Conn.Exec(ctx, `UPDATE mail_tasks SET tracking_requested = true`); err != nil {
		t.Fatal(err)
	}

	if _, err := db.RunRecipientRetention(ctx, RecipientRetentionOptions{Mode: RecipientRetentionApply, ContentRetentionDays: 365}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RunTrackingRetention(ctx, TrackingRetentionOptions{Mode: tracking.RetentionApply}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]struct {
		task uuid.UUID
		over bool
	}{
		"waiting for its time": {waiting, false}, "going out now": {firing, false}, "gone out an hour ago": {fresh, false},
		"gone out long ago": {old, true}, "given up long ago": {given, true},
	} {
		var emptied, closed bool
		if err := db.Conn.QueryRow(ctx, `SELECT body_variables = '{}'::jsonb, tracking_closed_at IS NOT NULL FROM mail_tasks WHERE id = $1`, want.task).
			Scan(&emptied, &closed); err != nil {
			t.Fatal(err)
		}
		if emptied != want.over || closed != want.over {
			t.Errorf("%s: variables emptied %v, tracking closed %v; want %v", name, emptied, closed, want.over)
		}
	}
}

// Account erasure stops the sends still to go to the person or that name them,
// and leaves nothing of them on a send that never went out.
func TestAccountErasureStopsTheSendsScheduledForThePerson(t *testing.T) {
	db := lifecycleStore(t)
	ctx := context.Background()
	const email, name = "deniz.arda@example.com", "Deniz Arda"
	single := func(state, to, recipient, variables string) uuid.UUID {
		task := seedSweepSend(t, db, sweepSend{age: time.Hour})
		schedule(t, db, task, state, -time.Hour)
		if _, err := db.Conn.Exec(ctx, `UPDATE mail_tasks SET schedule_recipient_name = $2, schedule_recipient_email = $3, body_variables = $4 WHERE id = $1`,
			task, recipient, to, variables); err != nil {
			t.Fatal(err)
		}
		return task
	}
	toThem := single("scheduled", "Deniz.Arda@example.com", name, `{"code":"1"}`)
	firing := single("firing", email, name, `{"code":"1"}`)
	cancelled := single("cancelled", email, name, `{"code":"1"}`)
	namesThem := single("scheduled", "ayse@example.com", "Ayşe Kaya", `{"BodyHtml":"Konuğumuz Deniz Arda"}`)
	other := single("scheduled", "ayse@example.com", "Ayşe Kaya", `{"BodyHtml":"Merhaba"}`)
	subject := uuid.NewString()
	if _, err := db.Conn.Exec(ctx, `UPDATE mail_tasks SET sent_by = $2 WHERE id = $1`, other, subject); err != nil {
		t.Fatal(err)
	}

	receipt, err := db.EraseAccount(ctx, AccountErasure{RequestID: uuid.New(), Subject: subject, Emails: []string{email}})
	if err != nil {
		t.Fatal(err)
	}
	counts := receiptCounts(t, receipt)
	if counts[AccountErasureSchedulesStopped] != 3 || counts[AccountErasureScheduleRecipientsCleared] != 3 {
		t.Errorf("counts %v, want 3 sends stopped and 3 recipients cleared", counts)
	}
	for label, want := range map[string]struct {
		task                    uuid.UUID
		state, reason, to, text string
	}{
		"scheduled for them": {toThem, "fire_failed", "account_erased", "", "{}"},
		"going out to them":  {firing, "fire_failed", "account_erased", "", "{}"},
		"cancelled, to them": {cancelled, "cancelled", "", "", "{}"},
		"naming them":        {namesThem, "fire_failed", "account_erased", "ayse@example.com", "{}"},
		"another's":          {other, "scheduled", "", "ayse@example.com", `{"BodyHtml": "Merhaba"}`},
	} {
		var state, reason, to, text, sender string
		if err := db.Conn.QueryRow(ctx, `SELECT schedule_state, COALESCE(fire_error, ''), schedule_recipient_email, body_variables::text, sent_by
		                                 FROM mail_tasks WHERE id = $1`, want.task).Scan(&state, &reason, &to, &text, &sender); err != nil {
			t.Fatal(err)
		}
		if state != want.state || reason != want.reason || to != want.to || text != want.text {
			t.Errorf("%s: %s (%s) to %q with %s", label, state, reason, to, text)
		}
		if sender == subject {
			t.Errorf("%s: still theirs", label)
		}
	}
	if n := queryCount(t, db, `SELECT count(*) FROM mail_task_events WHERE kind = 'schedule_failed' AND reason = 'account_erased'`); n != 3 {
		t.Errorf("%d sends' events say why they stopped, want 3", n)
	}
	if n := queryCount(t, db, `SELECT count(*) FROM mail_engine_events WHERE kind = 'schedule_fire_failed'`); n != 3 {
		t.Errorf("the engine counts %d sends given up, want 3", n)
	}
	if n := queryCount(t, db, `SELECT count(*) FROM mail_tasks WHERE schedule_recipient_name = $1`, name); n != 0 {
		t.Errorf("%d sends still name the person", n)
	}
}

// An erasure that comes while a process writes the rows of a send to the person
// waits for it, then deletes the mail it queued: the send was going out when
// the erasure looked, and must not leave the person a mail behind it.
func TestAccountErasureWaitsForASendGoingOutToThePerson(t *testing.T) {
	db := lifecycleStore(t)
	ctx := context.Background()
	const email = "deniz.arda@example.com"
	task := seedSweepSend(t, db, sweepSend{age: time.Hour})
	schedule(t, db, task, "firing", time.Minute)
	if _, err := db.Conn.Exec(ctx, `UPDATE mail_tasks SET schedule_recipient_name = 'Deniz Arda', schedule_recipient_email = $2, body_variables = '{"code":"1"}'
	                                WHERE id = $1`, task, email); err != nil {
		t.Fatal(err)
	}

	// As the process firing it does: its rows and fired in one transaction.
	firing, err := db.Conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = firing.Rollback(ctx) }()
	if _, err := firing.Exec(ctx, `
		UPDATE mail_tasks
		SET schedule_state = 'fired', fired_at = now(), schedule_due_at = NULL, schedule_claimed_by = NULL, schedule_claimed_at = NULL,
		    schedule_recipient_name = NULL, schedule_recipient_email = NULL
		WHERE id = $1`, task); err != nil {
		t.Fatal(err)
	}
	if _, err := firing.Exec(ctx, `
		INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status)
		VALUES ($1, 'Deniz Arda', $2, 'Kodun', '1', 'pending')`, task, email); err != nil {
		t.Fatal(err)
	}

	type answer struct {
		receipt *AccountErasureReceipt
		err     error
	}
	erased := make(chan answer, 1)
	go func() {
		receipt, err := db.EraseAccount(ctx, AccountErasure{RequestID: uuid.New(), Subject: uuid.NewString(), Emails: []string{email}})
		erased <- answer{receipt, err}
	}()
	waitForLockWait(t, db, "%schedule_state = 'fire_failed'%")
	if err := firing.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got := <-erased
	if got.err != nil {
		t.Fatal(got.err)
	}
	if counts := receiptCounts(t, got.receipt); counts[AccountErasureSchedulesStopped] != 0 || counts[AccountErasureQueueRowsDeleted] != 1 {
		t.Errorf("counts %v, want no send stopped and its 1 row deleted", counts)
	}
	if n := queryCount(t, db, `SELECT count(*) FROM mail_queue WHERE task_id = $1`, task); n != 0 {
		t.Errorf("%d mails to the person are left", n)
	}
	if n := queryCount(t, db, `SELECT count(*) FROM mail_tasks WHERE id = $1 AND schedule_state = 'fired' AND body_variables = '{}'`, task); n != 1 {
		t.Error("the send that went out is not there without its variables")
	}
	if n := queryCount(t, db, `SELECT count(*) FROM mail_engine_events`); n != 0 {
		t.Errorf("the engine counts %d sends given up, want none", n)
	}
}

// mail_task_status() of a scheduled send, in every state, beside what its rows
// say once it has some.
func TestTheStatusOfAScheduledSend(t *testing.T) {
	db := lifecycleStore(t)
	for _, tc := range []struct {
		name, state string
		ago         time.Duration
		statuses    []string
		want        string
	}{
		{"waiting", "scheduled", -time.Hour, nil, "scheduled"},
		{"waiting for another attempt", "scheduled", time.Hour, nil, "scheduled"},
		{"going out now", "firing", time.Second, nil, "scheduled"},
		{"given up", "fire_failed", 3 * time.Hour, nil, "fire_failed"},
		{"cancelled", "cancelled", 0, nil, "cancelled"},
		{"just gone out, no row yet", "fired", time.Second, nil, "sending"},
		{"gone out to nobody", "fired", time.Hour, nil, "failed"},
		{"gone out, waiting for its turn", "fired", time.Hour, []string{"sent", "pending"}, "sending"},
		{"gone out", "fired", time.Hour, []string{"sent", "sent"}, "sent"},
		{"gone out, one failed", "fired", time.Hour, []string{"sent", "failed"}, "failed"},
		{"sent at once", "", 0, []string{"sent"}, "sent"},
	} {
		task := seedSweepSend(t, db, sweepSend{age: 24 * time.Hour, statuses: tc.statuses})
		if tc.state != "" {
			schedule(t, db, task, tc.state, tc.ago)
		}
		if got := queryString(t, db, `SELECT mail_task_status($1)`, task); got == nil || *got != tc.want {
			t.Errorf("%s: %v, want %s", tc.name, got, tc.want)
		}
	}
}
