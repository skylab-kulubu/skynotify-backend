package mailer_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/migrations"
	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

// classRow is a queue row's outcome with its failure class and whether its
// send was stamped as begun.
type classRow struct {
	status, error, class string
	attempts             int
	started              bool
}

func classRowOf(t *testing.T, db *database.Store, id uuid.UUID) classRow {
	t.Helper()
	var row classRow
	if err := db.Conn.QueryRow(context.Background(), `
		SELECT status::text, coalesce(error, ''), coalesce(failure_class, ''), attempts, send_started_at IS NOT NULL
		FROM mail_queue WHERE id = $1`, id).
		Scan(&row.status, &row.error, &row.class, &row.attempts, &row.started); err != nil {
		t.Fatal(err)
	}
	return row
}

// bulkQueue is a migrated database with n bulk rows (priority 0, a list's)
// due now, pending.
func bulkQueue(t *testing.T, n int) (*database.Store, []uuid.UUID) {
	t.Helper()
	db, ids := pendingQueue(t, n)
	if _, err := db.Conn.Exec(context.Background(), `UPDATE mail_queue SET priority = 0`); err != nil {
		t.Fatal(err)
	}
	return db, ids
}

// expireLeases ages every claim past the lease (10 minutes by default).
func expireLeases(t *testing.T, db *database.Store) {
	t.Helper()
	if _, err := db.Conn.Exec(context.Background(),
		`UPDATE mail_queue SET claimed_at = NOW() - INTERVAL '11 minutes' WHERE status = 'processing'`); err != nil {
		t.Fatal(err)
	}
}

// A send that fails for good writes why: the relay's refusal of the address
// is permanent at once, a refusal worth trying again is transient once the
// attempts ran out, and an address that cannot be parsed is permanent.
func TestASendThatFailsForGoodWritesItsClass(t *testing.T) {
	for _, tc := range []struct {
		name, verb, reply, address string
		attemptsBefore             int
		class, error               string
	}{
		{"550 5.1.1 to RCPT", "RCPT", "550 5.1.1 no such user", "alici@example.com", 0, "permanent", "smtp_rejected: RCPT TO 550 5.1.1"},
		{"451 4.x, the last attempt", "RCPT", "451 4.3.0 try again later", "alici@example.com", 4, "transient", "smtp_deferred: RCPT TO 451 4.3.0"},
		{"5.7.x, the last attempt", "RCPT", "554 5.7.1 relay access denied", "alici@example.com", 4, "transient", "smtp_deferred: RCPT TO 554 5.7.1"},
		{"an address that cannot be parsed", "", "", "not an address", 0, "permanent", "invalid_recipient: not sent, the recipient's name and address could not be parsed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			captureMailerLogs(t)
			db, ids := bulkQueue(t, 1)
			if _, err := db.Conn.Exec(context.Background(),
				`UPDATE mail_queue SET attempts = $1, recipient_email = $2`, tc.attemptsBefore, tc.address); err != nil {
				t.Fatal(err)
			}
			relay := startAnsweringRelay(t, tc.verb, tc.reply)
			m := mailer.NewMailer(db, answeringConfig(relay), mailer.SenderOn)
			plainSMTP(m)
			startMailer(t, m, 1)
			m.Wake()

			var row classRow
			waitFor(t, "the row to fail", 10*time.Second, func() bool {
				row = classRowOf(t, db, ids[0])
				return row.status == "failed"
			})
			if row.class != tc.class || row.error != tc.error || row.attempts != tc.attemptsBefore+1 {
				t.Fatalf("failed row = %+v, want class %s with %q after attempt %d", row, tc.class, tc.error, tc.attemptsBefore+1)
			}
		})
	}
}

// A retry is not a failure for good: the row goes back to pending with no
// class, and its send no longer counts as begun (the relay refused it), so a
// process that dies before the next try leaves it pending, not uncertain.
func TestARetryClearsTheSendStart(t *testing.T) {
	captureMailerLogs(t)
	db, ids := bulkQueue(t, 1)
	relay := startAnsweringRelay(t, "RCPT", "451 4.3.0 try again later")
	m := mailer.NewMailer(db, answeringConfig(relay), mailer.SenderOn)
	plainSMTP(m)
	startMailer(t, m, 1)
	m.Wake()

	var row classRow
	waitFor(t, "the retry", 10*time.Second, func() bool {
		row = classRowOf(t, db, ids[0])
		return row.attempts == 1
	})
	if row.status != "pending" || row.class != "" || row.started {
		t.Fatalf("retried row = %+v, want pending, no class, its send start cleared", row)
	}
}

// Graph's answers are classified by graphFailure's one table: the address
// refused (400 ErrorInvalidRecipients) or a mail too large (413) is
// permanent; a throttled send (429, 503) is transient and keeps its
// Retry-After, whose own path (holding the bulk lane) is bulk_guard.go's.
func TestGraphAnswersHaveTheClassOfTheirKind(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name   string
		status int
		body   string
		class  string
	}{
		{"429 throttled", http.StatusTooManyRequests, `{"error":{"code":"ApplicationThrottled"}}`, "transient"},
		{"503 unavailable", http.StatusServiceUnavailable, ``, "transient"},
		{"403 not granted yet", http.StatusForbidden, `{"error":{"code":"ErrorAccessDenied"}}`, "transient"},
		{"400 invalid recipients", http.StatusBadRequest, `{"error":{"code":"ErrorInvalidRecipients"}}`, "permanent"},
		{"413 too large", http.StatusRequestEntityTooLarge, ``, "permanent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := mailer.GraphFailure(tc.status, []byte(tc.body), http.Header{"Retry-After": []string{"30"}}, now)
			if got := mailer.SendFailureClass(err); got != tc.class {
				t.Errorf("class of %v = %s, want %s", err, got, tc.class)
			}
		})
	}
	if got := mailer.SendFailureClass(errors.New("send failed: connection reset")); got != "transient" {
		t.Errorf("class of a dropped connection = %s, want transient", got)
	}
}

// Two processes on one database. The first begins a bulk row's send (the
// relay has the DATA command) and goes away; once its lease runs out, the
// second process writes the row failed, uncertain, and never sends it: the
// mail may have gone out. A bulk row taken but whose send never began goes
// back to pending and is sent, once.
func TestABulkRowWhoseSendBeganIsUncertainAfterItsLease(t *testing.T) {
	logs := captureMailerLogs(t)
	db, ids := bulkQueue(t, 1)
	stalled := startScriptedRelay(t, "DATA")
	first := mailer.NewMailer(db, relayConfig(stalled), mailer.SenderOn)
	plainSMTP(first)
	ctx, die := context.WithCancel(context.Background())
	t.Cleanup(die)
	first.Start(ctx, 1)
	first.Wake()
	select {
	case <-stalled.stalled:
	case <-time.After(10 * time.Second):
		t.Fatal("the send did not reach DATA")
	}
	if row := classRowOf(t, db, ids[0]); row.status != "processing" || !row.started {
		t.Fatalf("row in DATA = %+v, want processing with its send stamped as begun", row)
	}
	// The process goes away mid-send, without writing an outcome.
	die()
	select {
	case <-first.Stopped():
	case <-time.After(5 * time.Second):
		t.Fatal("the first process did not stop")
	}
	expireLeases(t, db)

	relay := newRelay()
	second := mailer.NewMailer(db, startFakeSMTP(t).config(), mailer.SenderOn)
	mailer.SetDeliver(second, relay.deliverAfter("second", 0))
	startMailer(t, second, 1)
	second.Wake()

	var row classRow
	waitFor(t, "the row to be written uncertain", 10*time.Second, func() bool {
		row = classRowOf(t, db, ids[0])
		return row.status != "processing"
	})
	time.Sleep(500 * time.Millisecond)
	row = classRowOf(t, db, ids[0])
	if row.status != "failed" || row.class != "uncertain" || row.error != "uncertain: lease_expired" || row.attempts != 0 {
		t.Fatalf("row whose send began = %+v, want failed, uncertain, no attempt counted", row)
	}
	if n := relay.count(); n != 0 {
		t.Fatalf("an uncertain row reached the relay %d times, want never", n)
	}
	var status string
	if err := db.Conn.QueryRow(context.Background(),
		`SELECT mail_task_status(task_id) FROM mail_queue WHERE id = $1`, ids[0]).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "failed" {
		t.Errorf("send with an uncertain row reads %q, want failed: someone should look", status)
	}
	found := false
	for _, line := range logs.lines(t) {
		if line["event"] == "mail_rows_uncertain" && line["count"] == float64(1) {
			found = true
		}
	}
	if !found {
		t.Error("no log line counts the row made uncertain")
	}
	// It is one of the engine's events, and a row that needs someone.
	if state := engineStateOf(t, second); state.Uncertain != 1 || state.Last24Hours.Uncertain != 1 || state.Retryable != 0 {
		t.Errorf("the engine's state is %+v, want one uncertain row and its event", state)
	}
	hasLines(t, second.Prometheus(), `skynotify_send_failures_total{lane="bulk",class="uncertain"} 1`, "skynotify_uncertain_rows 1")
}

func TestABulkRowWhoseSendNeverBeganGoesBackAfterItsLease(t *testing.T) {
	captureMailerLogs(t)
	db, ids := bulkQueue(t, 1)
	first := mailer.NewMailer(db, startFakeSMTP(t).config(), mailer.SenderOn)
	ctx, die := context.WithCancel(context.Background())
	t.Cleanup(die)
	// The row is taken and handed to no worker: the process goes away before
	// its send begins.
	mailer.StartWithoutWorkers(first, ctx, 1)
	first.Wake()
	waitFor(t, "the first process to take the row", 10*time.Second, func() bool {
		return classRowOf(t, db, ids[0]).status == "processing"
	})
	die()
	if row := classRowOf(t, db, ids[0]); row.started {
		t.Fatalf("a row no worker began = %+v, stamped as begun", row)
	}
	expireLeases(t, db)

	relay := newRelay()
	second := mailer.NewMailer(db, startFakeSMTP(t).config(), mailer.SenderOn)
	mailer.SetDeliver(second, relay.deliverAfter("second", 0))
	startMailer(t, second, 1)
	second.Wake()
	waitFor(t, "the row to be sent", 10*time.Second, func() bool {
		return classRowOf(t, db, ids[0]).status == "sent"
	})
	if n := relay.count(); n != 1 {
		t.Fatalf("the row reached the relay %d times, want once", n)
	}
	if row := classRowOf(t, db, ids[0]); row.class != "" {
		t.Errorf("sent row = %+v, want no class", row)
	}
}

// The system lane is put back after its lease as before, stamped or not: a
// login code is worth a second mail.
func TestASystemRowIsPutBackAfterItsLease(t *testing.T) {
	captureMailerLogs(t)
	db, ids := pendingQueue(t, 1)
	if _, err := db.Conn.Exec(context.Background(), `
		UPDATE mail_queue SET status = 'processing', claimed_by = 'gone', claimed_at = NOW() - INTERVAL '11 minutes',
		                      send_started_at = NOW() - INTERVAL '11 minutes'`); err != nil {
		t.Fatal(err)
	}
	relay := newRelay()
	m := mailer.NewMailer(db, startFakeSMTP(t).config(), mailer.SenderOn)
	mailer.SetDeliver(m, relay.deliverAfter("m", 0))
	startMailer(t, m, 1)
	m.Wake()
	waitFor(t, "the system row to be sent", 10*time.Second, func() bool {
		return classRowOf(t, db, ids[0]).status == "sent"
	})
}

// An uncertain row keeps the claim that began its send: when that process
// was only slow and writes sent after all, the row is sent, not uncertain.
// Any other claim's outcome does not land.
func TestALateSentResolvesAnUncertainRow(t *testing.T) {
	captureMailerLogs(t)
	db, ids := bulkQueue(t, 1)
	ctx := context.Background()
	var claimedAt time.Time
	if err := db.Conn.QueryRow(ctx, `
		UPDATE mail_queue SET status = 'processing', claimed_by = 'slow', claimed_at = NOW() - INTERVAL '11 minutes',
		                      send_started_at = NOW() - INTERVAL '11 minutes'
		RETURNING claimed_at`).Scan(&claimedAt); err != nil {
		t.Fatal(err)
	}
	m := mailer.NewMailer(db, startFakeSMTP(t).config(), mailer.SenderOn)
	mailer.SetDeliver(m, func(context.Context, database.MailQueue) error {
		t.Error("an uncertain row was sent")
		return nil
	})
	startMailer(t, m, 1)
	waitFor(t, "the row to be written uncertain", 10*time.Second, func() bool {
		return classRowOf(t, db, ids[0]).class == "uncertain"
	})

	if n, err := db.SetMailQueueItemSent(ctx, database.SetMailQueueItemSentParams{
		ID: ids[0], ClaimedBy: "another", ClaimedAt: claimedAt,
	}); err != nil || n != 0 {
		t.Fatalf("another claim's sent: %d rows, %v; want none", n, err)
	}
	if n, err := db.SetMailQueueItemSent(ctx, database.SetMailQueueItemSentParams{
		ID: ids[0], ClaimedBy: "slow", ClaimedAt: claimedAt,
	}); err != nil || n != 1 {
		t.Fatalf("the slow claim's sent: %d rows, %v; want the row", n, err)
	}
	if row := classRowOf(t, db, ids[0]); row.status != "sent" || row.class != "" || row.error != "" {
		t.Fatalf("row after the late sent = %+v, want sent, no class, no error", row)
	}
}

// failureClassOf (Go) and mail_failure_class() (SQL) read every reason
// SkyNotify writes, and the prefixes of the replies, the same way; a reason
// no rule knows is permanent.
func TestFailureClassOfMatchesSQL(t *testing.T) {
	postgres := testpostgres.StartDatabase(t)
	if _, err := migrations.Run(context.Background(), postgres.URL, 0); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ reason, class string }{
		{"cancelled", "cancelled"},
		{"uncertain: lease_expired", "uncertain"},
		{"reserved_domain: not sent, the address is in a domain reserved by RFC 2606/6761", "reserved"},
		{"suppressed: bounce 5.1.1", "suppressed"},
		{"suppressed: operator manual", "suppressed"},
		{"suppressed: same_person", "same_person"},
		{"suppressed: unsubscribed", "preference"},
		{"suppressed: no_promotional_consent", "preference"},
		{"suppressed: no_announcement_consent", "preference"},
		{"preference: opted_out", "preference"},
		{"preference: inactive", "preference"},
		{"preference: ambiguous", "preference"},
		{"preference: unavailable", "transient"},
		{"consent: unavailable", "transient"},
		{"preference: category_unknown", "permanent"},
		{"preference: something_new", "permanent"},
		{"unsubscribe_missing", "permanent"},
		{"render subject: template: subject:1:2: executing", "render"},
		{"smtp_rejected: RCPT TO 550 5.1.1", "permanent"},
		{"smtp_deferred: RCPT TO 451 4.3.0", "transient"},
		{"graph_rejected: 400 ErrorInvalidRecipients", "permanent"},
		{"graph_deferred: 429 ApplicationThrottled retry-after 30s", "transient"},
		{"send failed: connection reset", "transient"},
		{"dial failed: connection refused", "transient"},
		{"invalid_recipient: not sent, the recipient's name and address could not be parsed", "permanent"},
		{"restore: gönderilmedi", "permanent"},
		{"no sender for channel \"sms\"", "permanent"},
		{"", "permanent"},
	} {
		if got := mailer.FailureClassOf(tc.reason); got != tc.class {
			t.Errorf("failureClassOf(%q) = %s, want %s", tc.reason, got, tc.class)
		}
		var got string
		if err := postgres.Pool.QueryRow(context.Background(), `SELECT mail_failure_class($1)`, tc.reason).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != tc.class {
			t.Errorf("mail_failure_class(%q) = %s, want %s", tc.reason, got, tc.class)
		}
	}
	var null string
	if err := postgres.Pool.QueryRow(context.Background(), `SELECT mail_failure_class(NULL)`).Scan(&null); err != nil {
		t.Fatal(err)
	}
	if null != "permanent" {
		t.Errorf("mail_failure_class(NULL) = %s, want permanent", null)
	}
}

// expectClass checks that the failed rows whose error is like pattern are
// there and all carry class: each path that writes a row failed writes its
// class.
func expectClass(t *testing.T, db *database.Store, pattern, class string) {
	t.Helper()
	var right, wrong int
	if err := db.Conn.QueryRow(context.Background(), `
		SELECT count(*) FILTER (WHERE failure_class = $2),
		       count(*) FILTER (WHERE failure_class IS DISTINCT FROM $2)
		FROM mail_queue WHERE status = 'failed' AND error LIKE $1`, pattern, class).Scan(&right, &wrong); err != nil {
		t.Fatal(err)
	}
	if right == 0 || wrong != 0 {
		t.Errorf("failed rows like %q: %d of class %s, %d of another; want all of it", pattern, right, class, wrong)
	}
}

// A take starts its claim with no send start: one an earlier claim or an image
// left on a pending row never makes the new claim's row uncertain before its
// own send begins. Taken and never sent, the row goes back after its lease.
func TestATakeClearsAnOldSendStart(t *testing.T) {
	captureMailerLogs(t)
	db, ids := bulkQueue(t, 1)
	if _, err := db.Conn.Exec(context.Background(),
		`UPDATE mail_queue SET send_started_at = NOW() - INTERVAL '1 hour'`); err != nil {
		t.Fatal(err)
	}
	first := mailer.NewMailer(db, startFakeSMTP(t).config(), mailer.SenderOn)
	ctx, die := context.WithCancel(context.Background())
	t.Cleanup(die)
	mailer.StartWithoutWorkers(first, ctx, 1)
	first.Wake()
	waitFor(t, "the first process to take the row", 10*time.Second, func() bool {
		return classRowOf(t, db, ids[0]).status == "processing"
	})
	if row := classRowOf(t, db, ids[0]); row.started {
		t.Fatalf("taken row = %+v, still carries the old send start", row)
	}
	die()
	expireLeases(t, db)

	relay := newRelay()
	second := mailer.NewMailer(db, startFakeSMTP(t).config(), mailer.SenderOn)
	mailer.SetDeliver(second, relay.deliverAfter("second", 0))
	startMailer(t, second, 1)
	second.Wake()
	waitFor(t, "the row to be sent", 10*time.Second, func() bool {
		return classRowOf(t, db, ids[0]).status == "sent"
	})
	if n := relay.count(); n != 1 {
		t.Fatalf("the row reached the relay %d times, want once", n)
	}
}

// A send cut off by shutdown before the relay took the connection (here in
// EHLO: not even MAIL FROM went out) is given back at once, its send start
// cleared and no attempt counted, instead of being written uncertain after
// its lease.
func TestASendCutOffInItsDialIsGivenBack(t *testing.T) {
	captureMailerLogs(t)
	db, ids := bulkQueue(t, 1)
	relay := startScriptedRelay(t, "EHLO")
	m := mailer.NewMailer(db, relayConfig(relay), mailer.SenderOn)
	plainSMTP(m)
	ctx, cut := context.WithCancel(context.Background())
	t.Cleanup(cut)
	m.Start(ctx, 1)
	m.Wake()
	select {
	case <-relay.stalled:
	case <-time.After(10 * time.Second):
		t.Fatal("the send did not reach EHLO")
	}
	if row := classRowOf(t, db, ids[0]); row.status != "processing" || !row.started {
		t.Fatalf("row in EHLO = %+v, want processing with its send stamped as begun", row)
	}
	cut()
	select {
	case <-m.Stopped():
	case <-time.After(5 * time.Second):
		t.Fatal("the process did not stop after the cut")
	}
	row := classRowOf(t, db, ids[0])
	if row.status != "pending" || row.started || row.attempts != 0 || row.class != "" {
		t.Fatalf("row cut off in its dial = %+v, want pending, no send start, no attempt, no class", row)
	}
	if claimed := leaseRows(t, db)[ids[0]].ClaimedBy; claimed != "" {
		t.Errorf("row cut off in its dial is still claimed by %q", claimed)
	}
	if n := relay.mailsTaken(); n != 0 {
		t.Errorf("the relay took %d mails", n)
	}
}

// The claim that began an uncertain row's send still writes its late refusal
// for good: the mail did not go out, and the row says why. Another claim's
// does not land.
func TestALateRefusalResolvesAnUncertainRow(t *testing.T) {
	captureMailerLogs(t)
	db, ids := bulkQueue(t, 1)
	ctx := context.Background()
	var claimedAt time.Time
	if err := db.Conn.QueryRow(ctx, `
		UPDATE mail_queue SET status = 'processing', claimed_by = 'slow', claimed_at = NOW() - INTERVAL '11 minutes',
		                      send_started_at = NOW() - INTERVAL '11 minutes'
		RETURNING claimed_at`).Scan(&claimedAt); err != nil {
		t.Fatal(err)
	}
	m := mailer.NewMailer(db, startFakeSMTP(t).config(), mailer.SenderOn)
	mailer.SetDeliver(m, func(context.Context, database.MailQueue) error {
		t.Error("an uncertain row was sent")
		return nil
	})
	startMailer(t, m, 1)
	waitFor(t, "the row to be written uncertain", 10*time.Second, func() bool {
		return classRowOf(t, db, ids[0]).class == "uncertain"
	})

	reason := "smtp_rejected: RCPT TO 550 5.1.1"
	if n, err := db.SetMailQueueItemFailed(ctx, database.SetMailQueueItemFailedParams{
		ID: ids[0], ClaimedBy: "another", ClaimedAt: claimedAt, Error: &reason, FailureClass: "permanent",
	}); err != nil || n != 0 {
		t.Fatalf("another claim's refusal: %d rows, %v; want none", n, err)
	}
	if n, err := db.SetMailQueueItemFailed(ctx, database.SetMailQueueItemFailedParams{
		ID: ids[0], ClaimedBy: "slow", ClaimedAt: claimedAt, Error: &reason, FailureClass: "permanent",
	}); err != nil || n != 1 {
		t.Fatalf("the slow claim's refusal: %d rows, %v; want the row", n, err)
	}
	if row := classRowOf(t, db, ids[0]); row.status != "failed" || row.class != "permanent" || row.error != reason {
		t.Fatalf("row after the late refusal = %+v, want failed, permanent, with the reply", row)
	}
}
