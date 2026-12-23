package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/internal/migrations"
	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

// Retrying a send's failures: POST /v1/mail_tasks/{id}/retry-failed,
// as production registers it.

const (
	retrySender = "51ef736f-72da-4a40-8791-d523199cf9f0"
	retryOther  = "5a3b2c1d-0000-4000-8000-000000000099"

	retryMain      = "50000000-0000-4000-8000-000000000001" // 3 transient, 2 permanent, 1 suppressed, 1 sent
	retryClasses   = "50000000-0000-4000-8000-000000000002" // one row of every other kind
	retrySingle    = "50000000-0000-4000-8000-000000000003"
	retryCancelled = "50000000-0000-4000-8000-000000000004"
	retryCleared   = "50000000-0000-4000-8000-000000000005"
	retryOld       = "50000000-0000-4000-8000-000000000006"
	retryPaused    = "50000000-0000-4000-8000-000000000007"
	retryDone      = "50000000-0000-4000-8000-000000000008"
	retrySuppress  = "50000000-0000-4000-8000-000000000009" // rows to addresses suppressed since they failed

	retryUncertainRow   = "5f000000-0000-4000-8000-000000000001"
	retrySuppressedRow  = "5f000000-0000-4000-8000-000000000002"
	retryAttachmentRow  = "5f000000-0000-4000-8000-000000000003"
	retrySuppressAttRow = "5f000000-0000-4000-8000-000000000004"
)

// retryFixture is a database holding the sends above, all by retrySender.
func retryFixture(t *testing.T) *database.Store {
	t.Helper()
	ctx := context.Background()
	postgres := testpostgres.StartDatabase(t)
	if _, err := migrations.Run(ctx, postgres.URL, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := postgres.Pool.Exec(ctx, `
		INSERT INTO templates (id, name, subject, html_content, plain_text_content, react_email_content)
		VALUES ('10000000-0000-4000-8000-000000000001', 'Duyuru', 'Duyuru', '<p>x</p>', 'x', '');
		INSERT INTO mailing_lists (id, name) VALUES ('20000000-0000-4000-8000-000000000001', 'Tüm üyeler');
		INSERT INTO mail_tasks (id, sent_by, template_id, mail_list_id, body_variables, send_failures) VALUES
		    ('`+retryMain+`', '`+retrySender+`', '10000000-0000-4000-8000-000000000001', '20000000-0000-4000-8000-000000000001', '{}', 3),
		    ('`+retryClasses+`', '`+retrySender+`', '10000000-0000-4000-8000-000000000001', '20000000-0000-4000-8000-000000000001', '{}', 0),
		    ('`+retryCancelled+`', '`+retrySender+`', '10000000-0000-4000-8000-000000000001', '20000000-0000-4000-8000-000000000001', '{}', 0),
		    ('`+retryCleared+`', '`+retrySender+`', '10000000-0000-4000-8000-000000000001', '20000000-0000-4000-8000-000000000001', '{}', 0),
		    ('`+retryOld+`', '`+retrySender+`', '10000000-0000-4000-8000-000000000001', '20000000-0000-4000-8000-000000000001', '{}', 0),
		    ('`+retryPaused+`', '`+retrySender+`', '10000000-0000-4000-8000-000000000001', '20000000-0000-4000-8000-000000000001', '{}', 0),
		    ('`+retryDone+`', '`+retrySender+`', '10000000-0000-4000-8000-000000000001', '20000000-0000-4000-8000-000000000001', '{}', 0),
		    ('`+retrySuppress+`', '`+retrySender+`', '10000000-0000-4000-8000-000000000001', '20000000-0000-4000-8000-000000000001', '{}', 0);
		INSERT INTO mail_tasks (id, sent_by, template_id, body_variables) VALUES
		    ('`+retrySingle+`', '`+retrySender+`', '10000000-0000-4000-8000-000000000001', '{}');
		UPDATE mail_tasks SET cancelled_at = now(), cancelled_by = '`+retrySender+`' WHERE id = '`+retryCancelled+`';
		UPDATE mail_tasks SET content_cleared_at = now() WHERE id = '`+retryCleared+`';
		UPDATE mail_tasks SET created_at = now() - INTERVAL '8 days' WHERE id = '`+retryOld+`';
		UPDATE mail_tasks SET paused_at = now(), paused_reason = 'operator', paused_by = '`+retrySender+`' WHERE id = '`+retryPaused+`';

		INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status, priority, attempts,
		                        error, failure_class, claimed_at, claimed_by, send_started_at) VALUES
		    ('`+retryMain+`', 'A', 'a@example.com', 'Duyuru', 'x', 'failed', 0, 5, 'smtp_deferred: RCPT TO 451 4.3.0', 'transient', now(), 'old', now()),
		    ('`+retryMain+`', 'B', 'b@example.com', 'Duyuru', 'x', 'failed', 0, 5, 'send failed: connection reset', 'transient', now(), 'old', NULL),
		    ('`+retryMain+`', 'C', 'c@example.com', 'Duyuru', 'x', 'failed', 0, 5, 'dial failed: timeout', NULL, NULL, NULL, NULL),
		    ('`+retryMain+`', 'D', 'd@example.com', 'Duyuru', 'x', 'failed', 0, 1, 'smtp_rejected: RCPT TO 550 5.1.1', 'permanent', NULL, NULL, NULL),
		    ('`+retryMain+`', 'E', 'e@example.com', 'Duyuru', 'x', 'failed', 0, 0, 'invalid_recipient: mail: no angle-addr', 'permanent', NULL, NULL, NULL),
		    ('`+retryMain+`', 'F', 'f@example.com', 'Duyuru', 'x', 'failed', 0, 0, 'suppressed: dsn 5.1.10', 'suppressed', NULL, NULL, NULL),
		    ('`+retryMain+`', 'G', 'g@example.com', 'Duyuru', 'x', 'sent', 0, 1, NULL, NULL, NULL, NULL, NULL),

		    ('`+retryClasses+`', 'H', 'h@example.com', 'Duyuru', 'x', 'failed', 0, 0, 'preference: opted_out', 'preference', NULL, NULL, NULL),
		    ('`+retryClasses+`', 'I', 'i@example.invalid', 'Duyuru', 'x', 'failed', 0, 0, 'reserved_domain: not sent', 'reserved', NULL, NULL, NULL),
		    ('`+retryClasses+`', 'J', 'j@example.com', 'Duyuru', 'x', 'failed', 0, 0, 'render subject: template: executing', 'render', NULL, NULL, NULL),
		    ('`+retryClasses+`', 'K', 'k@example.com', 'Duyuru', 'x', 'failed', 0, 0, 'cancelled', 'cancelled', NULL, NULL, NULL),
		    ('`+retryClasses+`', 'L', 'l@example.com', 'Duyuru', 'x', 'failed', 0, 1, 'smtp_rejected: RCPT TO 550 5.1.1', 'permanent', NULL, NULL, NULL),
		    ('`+retryClasses+`', 'M', 'm@example.com', 'Duyuru', 'x', 'failed', 0, 5, 'smtp_deferred: RCPT TO 451 4.3.0', 'transient', NULL, NULL, NULL),
		    ('`+retryClasses+`', 'Silinmiş kullanıcı', '', '', '', 'failed', 0, 5, NULL, 'transient', NULL, NULL, NULL),

		    ('`+retrySingle+`', 'P', 'p@example.com', 'Kod', 'x', 'failed', 1, 5, 'send failed: connection reset', 'transient', NULL, NULL, NULL),
		    ('`+retryCancelled+`', 'Q', 'q@example.com', 'Duyuru', 'x', 'failed', 0, 5, 'send failed: connection reset', 'transient', NULL, NULL, NULL),
		    ('`+retryCleared+`', 'R', 'r@example.com', '', '', 'failed', 0, 5, 'send failed: connection reset', 'transient', NULL, NULL, NULL),
		    ('`+retryOld+`', 'S', 's@example.com', 'Duyuru', 'x', 'failed', 0, 5, 'send failed: connection reset', 'transient', NULL, NULL, NULL),
		    ('`+retryPaused+`', 'T', 't@example.com', 'Duyuru', 'x', 'failed', 0, 5, 'send failed: connection reset', 'transient', NULL, NULL, NULL),
		    ('`+retryDone+`', 'U', 'u@example.com', 'Duyuru', 'x', 'sent', 0, 1, NULL, NULL, NULL, NULL, NULL);

		INSERT INTO mail_queue (id, task_id, recipient_full_name, recipient_email, subject, body, status, priority, attempts,
		                        error, failure_class, claimed_at, claimed_by, send_started_at) VALUES
		    ('`+retryUncertainRow+`', '`+retryClasses+`', 'N', 'n@example.com', 'Duyuru', 'x', 'failed', 0, 1, 'uncertain: lease_expired', 'uncertain', now(), 'gone-replica', now()),
		    ('`+retrySuppressedRow+`', '`+retryClasses+`', 'O', 'O@Example.com ', 'Duyuru', 'x', 'failed', 0, 5, 'smtp_deferred: RCPT TO 451 4.3.0', 'transient', NULL, NULL, NULL),
		    ('`+retryAttachmentRow+`', '`+retryClasses+`', 'V', 'v@example.com', 'Bilet', 'x', 'failed', 0, 5, 'send failed: connection reset', 'transient', NULL, NULL, NULL);
		INSERT INTO mail_attachments (queue_id, position, filename, content_type, size_bytes, content)
		VALUES ('`+retryAttachmentRow+`', 1, 'bilet.pdf', 'application/pdf', 10, NULL);
		INSERT INTO mail_queue (id, task_id, recipient_full_name, recipient_email, subject, body, status, priority, attempts,
		                        error, failure_class, claimed_at, claimed_by, send_started_at, manual_retries) VALUES
		    ('`+retrySuppressAttRow+`', '`+retrySuppress+`', 'S3', 's3@example.com', 'Bilet', 'x', 'failed', 0, 5, 'send failed: connection reset', 'transient', NULL, NULL, NULL, 0);
		INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status, priority, attempts,
		                        error, failure_class, claimed_at, claimed_by, send_started_at, manual_retries) VALUES
		    ('`+retrySuppress+`', 'S1', 's1@example.com', 'Duyuru', 'x', 'failed', 0, 1, 'uncertain: lease_expired', 'uncertain', now(), 'gone-replica', now(), 0),
		    ('`+retrySuppress+`', 'S2', 's2@example.com', 'Duyuru', 'x', 'failed', 0, 5, 'send failed: connection reset', 'transient', NULL, NULL, NULL, 3),
		    ('`+retrySuppress+`', 'S4', 's4@example.com', 'Duyuru', 'x', 'failed', 0, 5, 'send failed: connection reset', 'transient', NULL, NULL, NULL, 0);
		INSERT INTO mail_attachments (queue_id, position, filename, content_type, size_bytes, content)
		VALUES ('`+retrySuppressAttRow+`', 1, 'bilet.pdf', 'application/pdf', 10, NULL);
		INSERT INTO mail_suppressions (address, source, reason_code) VALUES
		    ('o@example.com', 'dsn', '5.1.1'), ('s1@example.com', 'smtp', '5.1.1'), ('s2@example.com', 'smtp', '5.1.1'),
		    ('s3@example.com', 'smtp', '5.1.1'), ('s4@example.com', 'smtp', '5.1.1');`); err != nil {
		t.Fatal(err)
	}
	return database.NewStore(postgres.Pool)
}

// retryApp serves the routes on store for a caller sub with roles.
func retryApp(store *database.Store, sub string, roles ...string) *fiber.App {
	app := fiber.New(fiber.Config{ErrorHandler: errorHandler})
	api := app.Group("/v1")
	api.Use(func(c fiber.Ctx) error {
		c.Locals("user_id", sub)
		c.Locals("user_name", "Ada Operatör")
		c.Locals("roles", roles)
		return c.Next()
	})
	auth := middlewares.NewAuthMiddleware("skynotify", "http://keycloak.invalid/realms/skylab", middlewares.AudienceOff)
	registerMailTaskRoutes(api, auth, handlers.NewMailHandler(store, idleMailer{}, noGroups{}))
	return app
}

type retryAnswer struct {
	Status int
	Code   string
	handlers.RetryFailedResult
}

func retry(t *testing.T, app *fiber.App, task, body string) retryAnswer {
	t.Helper()
	answer, err := retryCall(app, task, body)
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

// retryCall is retry for a goroutine of a test: it returns its error.
func retryCall(app *fiber.App, task, body string) (retryAnswer, error) {
	request := httptest.NewRequest(fiber.MethodPost, "/v1/mail_tasks/"+task+"/retry-failed", strings.NewReader(body))
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := app.Test(request, fiber.TestConfig{Timeout: 30 * time.Second})
	if err != nil {
		return retryAnswer{}, err
	}
	answer := retryAnswer{Status: response.StatusCode}
	if response.StatusCode >= 400 {
		var refusal struct {
			Code   string `json:"code"`
			Params struct {
				Left handlers.RetryLeft `json:"left"`
			} `json:"params"`
		}
		if err := json.NewDecoder(response.Body).Decode(&refusal); err != nil {
			return answer, err
		}
		answer.Code, answer.Left = refusal.Code, refusal.Params.Left
	} else if err := json.NewDecoder(response.Body).Decode(&answer.RetryFailedResult); err != nil {
		return answer, err
	}
	return answer, nil
}

func TestRetryPutsBackTheTransientFailuresOnly(t *testing.T) {
	store := retryFixture(t)
	ctx := context.Background()
	app := retryApp(store, retrySender, "skynotify:access", "skynotify:mails:write", "skynotify:mails:read")

	got := retry(t, app, retryMain, "")
	if got.Status != fiber.StatusOK || got.Requeued != 3 || got.Round != 1 || got.Paused {
		t.Fatalf("retry answered %+v, want 200, 3 put back, round 1, not paused", got)
	}
	if want := (handlers.RetryLeft{Permanent: 2, Suppressed: 1}); got.Left != want {
		t.Fatalf("left %+v, want %+v", got.Left, want)
	}

	// The three are pending with their attempts afresh, due now, their
	// error kept in last_failure, nothing of the attempt that failed them.
	rows, err := store.Conn.Query(ctx, `
		SELECT recipient_email, status::text, attempts, next_attempt_at <= now(), error IS NULL, failure_class IS NULL,
		       COALESCE(last_failure, ''), manual_retries, claimed_at IS NULL AND claimed_by IS NULL, send_started_at IS NULL
		FROM mail_queue WHERE task_id = $1 AND recipient_email IN ('a@example.com', 'b@example.com', 'c@example.com')
		ORDER BY recipient_email`, retryMain)
	if err != nil {
		t.Fatal(err)
	}
	wantLast := map[string]string{
		"a@example.com": "smtp_deferred: RCPT TO 451 4.3.0",
		"b@example.com": "send failed: connection reset",
		"c@example.com": "dial failed: timeout",
	}
	n := 0
	for rows.Next() {
		var (
			email, status, last                             string
			attempts                                        int
			due, errorGone, classGone, claimGone, stampGone bool
			manual                                          int16
		)
		if err := rows.Scan(&email, &status, &attempts, &due, &errorGone, &classGone, &last, &manual, &claimGone, &stampGone); err != nil {
			t.Fatal(err)
		}
		n++
		if status != "pending" || attempts != 0 || !due || !errorGone || !classGone || last != wantLast[email] || manual != 1 || !claimGone || !stampGone {
			t.Fatalf("%s after the retry: status %s attempts %d due %v error gone %v class gone %v last %q manual %d claim gone %v stamp gone %v",
				email, status, attempts, due, errorGone, classGone, last, manual, claimGone, stampGone)
		}
	}
	if err := rows.Err(); err != nil || n != 3 {
		t.Fatalf("read %d put back rows, %v", n, err)
	}
	var stillFailed int
	if err := store.Conn.QueryRow(ctx, `SELECT count(*) FROM mail_queue WHERE task_id = $1 AND status = 'failed' AND manual_retries = 0`, retryMain).Scan(&stillFailed); err != nil || stillFailed != 3 {
		t.Fatalf("%d permanent and suppressed rows left failed untouched, %v; want 3", stillFailed, err)
	}

	// The send counts its round, its failure rate afresh, and the event.
	var rounds int16
	var failures int
	if err := store.Conn.QueryRow(ctx, `SELECT retry_rounds, send_failures FROM mail_tasks WHERE id = $1`, retryMain).Scan(&rounds, &failures); err != nil || rounds != 1 || failures != 0 {
		t.Fatalf("send after the retry: retry_rounds %d send_failures %d, %v; want 1 and 0", rounds, failures, err)
	}
	var kind, actor, name string
	var count int
	var reason *string
	if err := store.Conn.QueryRow(ctx, `SELECT kind, actor_sub, actor_name, count, reason FROM mail_task_events WHERE task_id = $1`, retryMain).
		Scan(&kind, &actor, &name, &count, &reason); err != nil || kind != "retry_requested" || actor != retrySender || name != "Ada Operatör" || count != 3 || reason != nil {
		t.Fatalf("event %s by %s (%s), count %d, reason %v, %v; want retry_requested by the sender, 3, no reason", kind, actor, name, count, reason, err)
	}

	// The send's detail and events tell it.
	request := httptest.NewRequest(fiber.MethodGet, "/v1/mail_tasks/"+retryMain, nil)
	response, err := app.Test(request, fiber.TestConfig{Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	var detail struct {
		Retryable   int64 `json:"retryable"`
		RetryRounds int   `json:"retry_rounds"`
	}
	if err := json.NewDecoder(response.Body).Decode(&detail); err != nil || detail.RetryRounds != 1 || detail.Retryable != 0 {
		t.Fatalf("detail after the retry: %+v, %v; want retry_rounds 1, retryable 0", detail, err)
	}
	request = httptest.NewRequest(fiber.MethodGet, "/v1/mail_tasks/"+retryMain+"/events", nil)
	response, err = app.Test(request, fiber.TestConfig{Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	var events []handlers.MailTaskEvent
	if err := json.NewDecoder(response.Body).Decode(&events); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range events {
		if e.Kind == handlers.SendEventRetryRequested {
			found = e.Actor != nil && e.Actor.Sub != nil && *e.Actor.Sub == retrySender && e.Counts != nil && e.Counts.Requeued != nil && *e.Counts.Requeued == 3
		}
	}
	if !found {
		t.Fatalf("events %+v carry no retry_requested by the sender with counts.requeued 3", events)
	}

	// The rows fail again: each may be put back by hand 3 times, the 4th
	// retry finds nothing and says why.
	for round := 2; round <= 4; round++ {
		if _, err := store.Conn.Exec(ctx, `
			UPDATE mail_queue SET status = 'failed', error = 'send failed: connection reset', failure_class = 'transient', attempts = 5
			WHERE task_id = $1 AND status = 'pending'`, retryMain); err != nil {
			t.Fatal(err)
		}
		got = retry(t, app, retryMain, "")
		if round <= 3 {
			if got.Status != fiber.StatusOK || got.Requeued != 3 || got.Round != round {
				t.Fatalf("retry %d answered %+v, want 3 put back, round %d", round, got, round)
			}
			continue
		}
		if got.Status != fiber.StatusConflict || got.Code != "mail_task.nothing_to_retry" {
			t.Fatalf("retry %d answered %+v, want 409 mail_task.nothing_to_retry", round, got)
		}
		if want := (handlers.RetryLeft{Permanent: 2, Suppressed: 1, Exhausted: 3}); got.Left != want {
			t.Fatalf("retry %d left %+v, want %+v", round, got.Left, want)
		}
	}
	if err := store.Conn.QueryRow(ctx, `SELECT retry_rounds FROM mail_tasks WHERE id = $1`, retryMain).Scan(&rounds); err != nil || rounds != 3 {
		t.Fatalf("retry_rounds %d after a retry that put nothing back, %v; want 3", rounds, err)
	}
}

func TestNoRetryReopensAFailureThatWouldFailAgain(t *testing.T) {
	store := retryFixture(t)
	ctx := context.Background()
	// The approver, asking for the uncertain rows too.
	app := retryApp(store, retryOther, "skynotify:access", handlers.MailApproverRole)

	got := retry(t, app, retryClasses, `{"include_uncertain": true}`)
	if got.Status != fiber.StatusOK || got.Requeued != 2 {
		t.Fatalf("retry answered %+v, want 200 with the transient row and the uncertain row put back", got)
	}
	// O's address was suppressed since it failed; V carried a Mail
	// attachment whose file is gone; the erased row's mail is gone.
	want := handlers.RetryLeft{Permanent: 1, Suppressed: 1, Preference: 1, Reserved: 1, Render: 1, Cancelled: 1, ContentGone: 1, AttachmentGone: 1}
	if got.Left != want {
		t.Fatalf("left %+v, want %+v", got.Left, want)
	}
	rows, err := store.Conn.Query(ctx, `SELECT recipient_full_name FROM mail_queue WHERE task_id = $1 AND status = 'pending' ORDER BY 1`, retryClasses)
	if err != nil {
		t.Fatal(err)
	}
	var pending []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		pending = append(pending, name)
	}
	if strings.Join(pending, ",") != "M,N" {
		t.Fatalf("pending after the retry: %v; want M (transient) and N (uncertain)", pending)
	}
	var class, errorText, last string
	if err := store.Conn.QueryRow(ctx, `SELECT failure_class, error, last_failure FROM mail_queue WHERE id = $1`, retrySuppressedRow).Scan(&class, &errorText, &last); err != nil ||
		class != "suppressed" || errorText != "suppressed: dsn 5.1.1" || last != "smtp_deferred: RCPT TO 451 4.3.0" {
		t.Fatalf("the row suppressed since: class %q error %q last %q, %v", class, errorText, last, err)
	}
	var claimGone bool
	if err := store.Conn.QueryRow(ctx, `SELECT claimed_by IS NULL AND claimed_at IS NULL AND send_started_at IS NULL FROM mail_queue WHERE id = $1`, retryUncertainRow).Scan(&claimGone); err != nil || !claimGone {
		t.Fatalf("the uncertain row put back keeps the claim of its first send (%v, %v): its late outcome would land on the new attempt", claimGone, err)
	}
	var reason string
	if err := store.Conn.QueryRow(ctx, `SELECT reason FROM mail_task_events WHERE task_id = $1 AND kind = 'retry_requested'`, retryClasses).Scan(&reason); err != nil || reason != "with_uncertain" {
		t.Fatalf("the event's reason is %q, %v; want with_uncertain", reason, err)
	}

	// Again: nothing is left worth a try, whatever is asked.
	got = retry(t, app, retryClasses, `{"include_uncertain": true}`)
	if got.Status != fiber.StatusConflict || got.Code != "mail_task.nothing_to_retry" {
		t.Fatalf("second retry answered %+v, want 409 mail_task.nothing_to_retry", got)
	}
}

func TestRetryLeavesTheUncertainRowsUnlessTheApproverAsks(t *testing.T) {
	store := retryFixture(t)
	ctx := context.Background()

	// The sender may retry their own send, not its uncertain rows.
	sender := retryApp(store, retrySender, "skynotify:access", "skynotify:mails:write")
	if got := retry(t, sender, retryClasses, `{"include_uncertain": true}`); got.Status != fiber.StatusForbidden || got.Code != "mail_task.retry_uncertain_forbidden" {
		t.Fatalf("the sender asking for the uncertain rows: %+v, want 403 mail_task.retry_uncertain_forbidden", got)
	}
	// Nor may a direct sender (YK: mails:write and mails:send): the uncertain ones are the approver's.
	announcer := retryApp(store, retryOther, "skynotify:access", "skynotify:mails:write", handlers.MailsSendRole)
	if got := retry(t, announcer, retryClasses, `{"include_uncertain": true}`); got.Status != fiber.StatusForbidden || got.Code != "mail_task.retry_uncertain_forbidden" {
		t.Fatalf("a direct sender asking for the uncertain rows: %+v, want 403", got)
	}
	got := retry(t, sender, retryClasses, `{"include_uncertain": false}`)
	if got.Status != fiber.StatusOK || got.Requeued != 1 || got.Left.Uncertain != 1 {
		t.Fatalf("the sender's retry answered %+v, want the transient row put back and the uncertain one left", got)
	}
	var status string
	if err := store.Conn.QueryRow(ctx, `SELECT status::text FROM mail_queue WHERE id = $1`, retryUncertainRow).Scan(&status); err != nil || status != "failed" {
		t.Fatalf("the uncertain row is %s, %v; want failed", status, err)
	}
}

func TestWhoMayRetryASend(t *testing.T) {
	store := retryFixture(t)
	if got := retry(t, retryApp(store, retryOther, "skynotify:access", "skynotify:mails:write"), retryMain, ""); got.Status != fiber.StatusForbidden {
		t.Fatalf("another list sender's retry answered %+v, want 403", got)
	}
	if got := retry(t, retryApp(store, retrySender, "skynotify:access", "skynotify:mails:read"), retryMain, ""); got.Status != fiber.StatusForbidden {
		t.Fatalf("a reader's retry answered %+v, want 403", got)
	}
	if got := retry(t, retryApp(store, retryOther, "skynotify:access", handlers.MailApproverRole), retryMain, ""); got.Status != fiber.StatusOK || got.Requeued != 3 {
		t.Fatalf("the approver's retry of another's send answered %+v, want 200", got)
	}
	if got := retry(t, retryApp(store, retryOther, "skynotify:access", "skynotify:mails:write", handlers.MailsSendRole), retryOld, ""); got.Code != "mail_task.retry_window_passed" {
		t.Fatalf("a direct sender's retry of another's send answered %+v, want it let past the role check", got)
	}
	if got := retry(t, retryApp(store, retryOther, "skynotify:access", "skynotify:announcements:send"), retryMain, ""); got.Status != fiber.StatusForbidden {
		t.Fatalf("the old announcements role's retry answered %+v, want 403", got)
	}
}

func TestASendThatCannotBeRetried(t *testing.T) {
	store := retryFixture(t)
	ctx := context.Background()
	app := retryApp(store, retrySender, "skynotify:access", "skynotify:mails:write")
	for task, code := range map[string]string{
		retrySingle:    "mail_task.not_bulk",
		retryCancelled: "mail_task.cancelled",
		retryCleared:   "mail_task.content_cleared",
		retryOld:       "mail_task.retry_window_passed",
		retryDone:      "mail_task.nothing_to_retry",
	} {
		if got := retry(t, app, task, ""); got.Status != fiber.StatusConflict || got.Code != code {
			t.Fatalf("retry of %s answered %+v, want 409 %s", task, got, code)
		}
	}
	if got := retry(t, app, "50000000-0000-4000-8000-0000000000ff", ""); got.Status != fiber.StatusNotFound {
		t.Fatalf("retry of an unknown send answered %+v, want 404", got)
	}
	var untouched int
	if err := store.Conn.QueryRow(ctx, `SELECT count(*) FROM mail_queue WHERE status = 'failed' AND manual_retries = 0 AND task_id = ANY($1::uuid[])`,
		[]string{retrySingle, retryCancelled, retryCleared, retryOld}).Scan(&untouched); err != nil || untouched != 4 {
		t.Fatalf("%d of the 4 refused sends' rows left as they were, %v", untouched, err)
	}

	// A paused send's rows come back parked: they go once it is resumed.
	got := retry(t, app, retryPaused, "")
	if got.Status != fiber.StatusOK || got.Requeued != 1 || !got.Paused {
		t.Fatalf("retry of a paused send answered %+v, want 200, 1 put back, paused", got)
	}
	var parked bool
	if err := store.Conn.QueryRow(ctx, `SELECT next_attempt_at >= '2999-01-01' FROM mail_queue WHERE task_id = $1 AND status = 'pending'`, retryPaused).Scan(&parked); err != nil || !parked {
		t.Fatalf("the paused send's row put back is parked: %v, %v", parked, err)
	}
	if resumed := control(t, app, retryPaused, "resume"); resumed.Status != fiber.StatusOK {
		t.Fatalf("resume answered %+v", resumed)
	}
	if err := store.Conn.QueryRow(ctx, `SELECT next_attempt_at >= '2999-01-01' FROM mail_queue WHERE task_id = $1 AND status = 'pending'`, retryPaused).Scan(&parked); err != nil || parked {
		t.Fatalf("after the resume the row is still parked: %v, %v", parked, err)
	}
}

// Two retries of one send at once put its rows back once: the second waits
// for the first's lock on the send and finds nothing left to put back.
func TestTwoRetriesAtOnceMakeOneRound(t *testing.T) {
	store := retryFixture(t)
	ctx := context.Background()
	app := retryApp(store, retrySender, "skynotify:access", "skynotify:mails:write")

	var wait sync.WaitGroup
	answers := make([]retryAnswer, 2)
	errs := make([]error, 2)
	start := make(chan struct{})
	for i := range answers {
		wait.Add(1)
		go func(i int) {
			defer wait.Done()
			<-start
			answers[i], errs[i] = retryCall(app, retryMain, "")
		}(i)
	}
	close(start)
	wait.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}

	ok, conflict := 0, 0
	for _, a := range answers {
		switch {
		case a.Status == fiber.StatusOK && a.Requeued == 3 && a.Round == 1:
			ok++
		case a.Status == fiber.StatusConflict && a.Code == "mail_task.nothing_to_retry":
			conflict++
		}
	}
	if ok != 1 || conflict != 1 {
		t.Fatalf("two retries at once answered %+v, want one 200 (3 put back, round 1) and one 409 nothing_to_retry", answers)
	}
	var rounds int16
	var events, manual int
	if err := store.Conn.QueryRow(ctx, `
		SELECT (SELECT retry_rounds FROM mail_tasks WHERE id = $1),
		       (SELECT count(*) FROM mail_task_events WHERE task_id = $1 AND kind = 'retry_requested'),
		       (SELECT max(manual_retries) FROM mail_queue WHERE task_id = $1)`, retryMain).Scan(&rounds, &events, &manual); err != nil ||
		rounds != 1 || events != 1 || manual != 1 {
		t.Fatalf("after two retries at once: rounds %d, events %d, most manual retries %d, %v; want 1, 1, 1", rounds, events, manual, err)
	}
}

// An address suppressed since its row failed: the row is not sent. A retry
// that puts nothing back writes nothing; one that does writes suppressed only
// the transient rows it would otherwise have put back — never an uncertain
// row (its first send may still answer), an exhausted one or one that
// carried an attachment.
func TestRetryWritesSuppressedOnlyTheRowsItWouldHavePutBack(t *testing.T) {
	store := retryFixture(t)
	ctx := context.Background()
	app := retryApp(store, retryOther, "skynotify:access", handlers.MailApproverRole)
	rowsAsTheyWere := func(when string) {
		t.Helper()
		var changed int
		if err := store.Conn.QueryRow(ctx, `
			SELECT count(*) FROM mail_queue
			WHERE task_id = $1 AND recipient_email IN ('s1@example.com', 's2@example.com', 's3@example.com')
			  AND (status <> 'failed' OR last_failure IS NOT NULL OR failure_class NOT IN ('transient', 'uncertain'))`, retrySuppress).Scan(&changed); err != nil {
			t.Fatal(err)
		}
		if changed != 0 {
			t.Fatalf("%s: %d of the uncertain, exhausted and attached rows were written", when, changed)
		}
	}
	want := handlers.RetryLeft{Suppressed: 1, Uncertain: 1, AttachmentGone: 1, Exhausted: 1}

	got := retry(t, app, retrySuppress, `{"include_uncertain": true}`)
	if got.Status != fiber.StatusConflict || got.Code != "mail_task.nothing_to_retry" || got.Left != want {
		t.Fatalf("retry with only suppressed addresses answered %+v, want 409 nothing_to_retry, left %+v", got, want)
	}
	rowsAsTheyWere("after the refused retry")
	var class string
	if err := store.Conn.QueryRow(ctx, `SELECT failure_class FROM mail_queue WHERE recipient_email = 's4@example.com'`).Scan(&class); err != nil || class != "transient" {
		t.Fatalf("a retry that put nothing back wrote the transient row %q, %v; want it left transient", class, err)
	}

	// One row to an address still allowed: this retry puts it back, and
	// writes suppressed the transient row it would have put back.
	if _, err := store.Conn.Exec(ctx, `
		INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status, priority, attempts, error, failure_class)
		VALUES ($1, 'S5', 's5@example.com', 'Duyuru', 'x', 'failed', 0, 5, 'send failed: connection reset', 'transient')`, retrySuppress); err != nil {
		t.Fatal(err)
	}
	got = retry(t, app, retrySuppress, `{"include_uncertain": true}`)
	if got.Status != fiber.StatusOK || got.Requeued != 1 || got.Left != want {
		t.Fatalf("retry answered %+v, want 1 put back, left %+v", got, want)
	}
	var errorText, last string
	if err := store.Conn.QueryRow(ctx, `SELECT failure_class, error, last_failure FROM mail_queue WHERE recipient_email = 's4@example.com'`).Scan(&class, &errorText, &last); err != nil ||
		class != "suppressed" || errorText != "suppressed: smtp 5.1.1" || last != "send failed: connection reset" {
		t.Fatalf("the transient row suppressed since: class %q error %q last %q, %v", class, errorText, last, err)
	}
	rowsAsTheyWere("after the retry that put a row back")
	var claimKept bool
	if err := store.Conn.QueryRow(ctx, `SELECT claimed_by = 'gone-replica' FROM mail_queue WHERE recipient_email = 's1@example.com'`).Scan(&claimKept); err != nil || !claimKept {
		t.Fatalf("the uncertain row lost the claim its late outcome lands on: %v, %v", claimKept, err)
	}
}

// GET /v1/mail_tasks/{id} counts what a retry would put back now: retryable
// without the uncertain rows, retryable_uncertain the uncertain ones
// include_uncertain would add, by the same rules (no attachment, mail kept,
// put back fewer than 3 times, address not suppressed). A send left with
// uncertain rows alone still shows the approver one to retry; a send a retry
// would refuse shows none.
func TestTheDetailCountsWhatARetryWouldPutBack(t *testing.T) {
	store := retryFixture(t)
	ctx := context.Background()
	app := retryApp(store, retryOther, "skynotify:access", "skynotify:mails:read", handlers.MailApproverRole)
	detail := func(task string) (int64, int64) {
		t.Helper()
		response, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/mail_tasks/"+task, nil), fiber.TestConfig{Timeout: 30 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		var d struct {
			Retryable          *int64 `json:"retryable"`
			RetryableUncertain *int64 `json:"retryable_uncertain"`
		}
		if err := json.NewDecoder(response.Body).Decode(&d); err != nil || d.Retryable == nil || d.RetryableUncertain == nil {
			t.Fatalf("detail of %s: %+v, %v; want retryable and retryable_uncertain", task, d, err)
		}
		return *d.Retryable, *d.RetryableUncertain
	}

	// M is transient, N uncertain; O's address is suppressed, V carried an
	// attachment, one row was erased.
	if transient, uncertain := detail(retryClasses); transient != 1 || uncertain != 1 {
		t.Fatalf("retryable %d, retryable_uncertain %d; want 1 and 1", transient, uncertain)
	}
	// The uncertain row alone left: the approver still has one to retry.
	if _, err := store.Conn.Exec(ctx, `UPDATE mail_queue SET failure_class = 'permanent', error = 'smtp_rejected: x' WHERE task_id = $1 AND recipient_full_name = 'M'`, retryClasses); err != nil {
		t.Fatal(err)
	}
	if transient, uncertain := detail(retryClasses); transient != 0 || uncertain != 1 {
		t.Fatalf("uncertain alone: retryable %d, retryable_uncertain %d; want 0 and 1", transient, uncertain)
	}
	// It is what a retry with include_uncertain puts back.
	if got := retry(t, app, retryClasses, `{"include_uncertain": true}`); got.Status != fiber.StatusOK || got.Requeued != 1 {
		t.Fatalf("retry answered %+v, want the uncertain row put back", got)
	}
	if transient, uncertain := detail(retryClasses); transient != 0 || uncertain != 0 {
		t.Fatalf("after the retry: retryable %d, retryable_uncertain %d; want 0 and 0", transient, uncertain)
	}
	// An uncertain row to a suppressed address is not counted.
	if transient, uncertain := detail(retrySuppress); transient != 0 || uncertain != 0 {
		t.Fatalf("suppressed addresses: retryable %d, retryable_uncertain %d; want 0 and 0", transient, uncertain)
	}
	// Put back 3 times already, or a send a retry refuses: none.
	if _, err := store.Conn.Exec(ctx, `
		INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status, priority, attempts, error, failure_class, manual_retries)
		VALUES ($1, 'W', 'w@example.com', 'Duyuru', 'x', 'failed', 0, 1, 'uncertain: lease_expired', 'uncertain', 3),
		       ($2, 'X', 'x@example.com', 'Duyuru', 'x', 'failed', 0, 1, 'uncertain: lease_expired', 'uncertain', 0),
		       ($3, 'Y', 'y@example.com', 'Duyuru', 'x', 'failed', 0, 1, 'uncertain: lease_expired', 'uncertain', 0),
		       ($4, 'Z', 'z@example.com', 'Kod', 'x', 'failed', 1, 1, 'uncertain: lease_expired', 'uncertain', 0)`,
		retryDone, retryOld, retryCancelled, retrySingle); err != nil {
		t.Fatal(err)
	}
	for _, task := range []string{retryDone, retryOld, retryCancelled, retrySingle} {
		if transient, uncertain := detail(task); transient != 0 || uncertain != 0 {
			t.Fatalf("%s: retryable %d, retryable_uncertain %d; want 0 and 0", task, transient, uncertain)
		}
	}
}
