package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

// One recipient's mail and its events (Posta takibi): GET /v1/mail_tasks/{id}/queue/{itemId} and
// GET /v1/mail_queue/{itemId}, as production registers them.

const (
	mailSend    = "40000000-0000-4000-8000-0000000000d1"
	mailOldSend = "40000000-0000-4000-8000-0000000000d2"
	mailCancel  = "40000000-0000-4000-8000-0000000000d3"
	// Ayşe opened and clicked; Bora's mail bounced and his address was
	// suppressed; Cem's address was suppressed before; Deniz was erased.
	mailAyse  = "50000000-0000-4000-8000-0000000000d1"
	mailBora  = "50000000-0000-4000-8000-0000000000d2"
	mailCem   = "50000000-0000-4000-8000-0000000000d3"
	mailDeniz = "50000000-0000-4000-8000-0000000000d4"
	// Eda's mail went out 100 days ago: her openings are gone.
	mailEda = "50000000-0000-4000-8000-0000000000d5"
	// Fuat's row was pending when its send was cancelled.
	mailFuat = "50000000-0000-4000-8000-0000000000d6"
	// A send whose tracking retention closed, and one whose mail went out
	// over more than 90 days.
	mailClosed = "40000000-0000-4000-8000-0000000000d4"
	mailLong   = "40000000-0000-4000-8000-0000000000d5"
	// Gül's row of the closed send; Hale's mail went out 100 days ago, İpek's
	// 10 days ago, both of the long send; İpek clicked a link whose address
	// was erased since.
	mailGul  = "50000000-0000-4000-8000-0000000000d7"
	mailHale = "50000000-0000-4000-8000-0000000000d8"
	mailIpek = "50000000-0000-4000-8000-0000000000d9"
	// Jale's row waits for its next attempt; Kaan's is held (its send paused).
	mailJale = "50000000-0000-4000-8000-0000000000da"
	mailKaan = "50000000-0000-4000-8000-0000000000db"
)

// recipientMailApp serves the routes to a reader with roles, on a database
// holding the mails above.
func recipientMailApp(t *testing.T, roles ...string) (*fiber.App, *database.Store) {
	t.Helper()
	ctx := context.Background()
	postgres := testpostgres.StartMigrated(t)
	if _, err := postgres.Pool.Exec(ctx, `
		INSERT INTO templates (id, key, name, subject, html_content, plain_text_content, react_email_content) VALUES
		    ('10000000-0000-4000-8000-0000000000d1', 'panel.bulten', 'Bülten', 'Bülten', '<p>x</p>', 'x', '');
		INSERT INTO mailing_lists (id, name) VALUES ('20000000-0000-4000-8000-0000000000d1', 'Tüm üyeler');
		INSERT INTO mail_tasks (id, sent_by, template_id, mail_list_id, body_variables, created_at, tracking_requested, cancelled_at, cancelled_by) VALUES
		    ('`+mailSend+`', 'yk-sub', '10000000-0000-4000-8000-0000000000d1', '20000000-0000-4000-8000-0000000000d1', '{}', now() - interval '2 days', true, NULL, NULL),
		    ('`+mailOldSend+`', 'yk-sub', '10000000-0000-4000-8000-0000000000d1', '20000000-0000-4000-8000-0000000000d1', '{}', now() - interval '100 days', true, NULL, NULL),
		    ('`+mailCancel+`', 'yk-sub', '10000000-0000-4000-8000-0000000000d1', '20000000-0000-4000-8000-0000000000d1', '{}', now() - interval '3 hours', false, now() - interval '1 hour', 'yk-sub');
		INSERT INTO mail_queue (id, task_id, recipient_full_name, recipient_email, subject, body, body_html, status, priority, error, failure_class, attempts, created_at, sent_at, tracking_token, tracking_skip_reason, manual_retries, last_failure) VALUES
		    ('`+mailAyse+`', '`+mailSend+`', 'Ayşe Kaya', 'ayse@example.com', 'Bülten', 'x', '<p>x</p>', 'sent', 0, NULL, NULL, 1, now() - interval '2 days', now() - interval '2 days' + interval '30 seconds', decode(md5('d1'), 'hex'), NULL, 1, '421 4.7.0 try later'),
		    ('`+mailBora+`', '`+mailSend+`', 'Bora Can', 'bora@example.com', 'Bülten', 'x', '<p>x</p>', 'sent', 0, NULL, NULL, 1, now() - interval '2 days', now() - interval '2 days' + interval '40 seconds', NULL, 'no_account', 0, NULL),
		    ('`+mailCem+`', '`+mailSend+`', 'Cem Er', 'cem@example.com', 'Bülten', 'x', '<p>x</p>', 'failed', 0, 'suppressed: dsn 5.1.1', 'suppressed', 0, now() - interval '2 days', NULL, NULL, NULL, 0, NULL),
		    ('`+mailDeniz+`', '`+mailSend+`', 'Silinmiş kullanıcı', '', '', '', NULL, 'sent', 0, NULL, NULL, 1, now() - interval '2 days', now() - interval '2 days' + interval '50 seconds', NULL, NULL, 0, NULL),
		    ('`+mailEda+`', '`+mailOldSend+`', 'Eda Su', 'eda@example.com', 'Bülten', 'x', '<p>x</p>', 'sent', 0, NULL, NULL, 1, now() - interval '100 days', now() - interval '100 days', decode(md5('d5'), 'hex'), NULL, 0, NULL),
		    ('`+mailFuat+`', '`+mailCancel+`', 'Fuat Ok', 'fuat@example.com', 'Bülten', 'x', '<p>x</p>', 'failed', 0, 'cancelled', 'cancelled', 0, now() - interval '3 hours', NULL, NULL, NULL, 0, NULL);
		INSERT INTO mail_tasks (id, sent_by, template_id, mail_list_id, body_variables, created_at, tracking_requested, tracking_closed_at) VALUES
		    ('`+mailClosed+`', 'yk-sub', '10000000-0000-4000-8000-0000000000d1', '20000000-0000-4000-8000-0000000000d1', '{}', now() - interval '5 days', true, now()),
		    ('`+mailLong+`', 'yk-sub', '10000000-0000-4000-8000-0000000000d1', '20000000-0000-4000-8000-0000000000d1', '{}', now() - interval '101 days', true, NULL);
		INSERT INTO mail_queue (id, task_id, recipient_full_name, recipient_email, subject, body, body_html, status, priority, attempts, created_at, sent_at, next_attempt_at, tracking_token) VALUES
		    ('`+mailGul+`', '`+mailClosed+`', 'Gül Ak', 'gul@example.com', 'Bülten', 'x', '<p>x</p>', 'sent', 0, 1, now() - interval '5 days', now() - interval '5 days', now() - interval '5 days', decode(md5('d7'), 'hex')),
		    ('`+mailHale+`', '`+mailLong+`', 'Hale Er', 'hale@example.com', 'Bülten', 'x', '<p>x</p>', 'sent', 0, 1, now() - interval '101 days', now() - interval '100 days', now() - interval '100 days', decode(md5('d8'), 'hex')),
		    ('`+mailIpek+`', '`+mailLong+`', 'İpek Su', 'ipek@example.com', 'Bülten', 'x', '<p>x</p>', 'sent', 0, 1, now() - interval '101 days', now() - interval '10 days', now() - interval '10 days', decode(md5('d9'), 'hex')),
		    ('`+mailJale+`', '`+mailSend+`', 'Jale Ok', 'jale@example.com', 'Bülten', 'x', '<p>x</p>', 'pending', 0, 1, now() - interval '2 days', NULL, now() + interval '1 hour', NULL),
		    ('`+mailKaan+`', '`+mailSend+`', 'Kaan Ok', 'kaan@example.com', 'Bülten', 'x', '<p>x</p>', 'pending', 0, 0, now() - interval '2 days', NULL, TIMESTAMPTZ '2999-01-01 00:00:00+00', NULL);
		INSERT INTO mail_task_links (id, task_id, link_token, position, url, url_cleared_reason) OVERRIDING SYSTEM VALUE VALUES
		    (33, '`+mailLong+`', decode('0102030405060733', 'hex'), 0, NULL, 'erased');
		INSERT INTO mail_task_links (id, task_id, link_token, position, url, label, label_source, role) OVERRIDING SYSTEM VALUE VALUES
		    (31, '`+mailSend+`', decode('0102030405060731', 'hex'), 0, 'https://yildizskylab.com/haber/eylul', 'Haberi oku', 'text', 'content');
		INSERT INTO mail_task_links (id, task_id, link_token, position, url) OVERRIDING SYSTEM VALUE VALUES
		    (32, '`+mailOldSend+`', decode('0102030405060732', 'hex'), 0, 'https://yildizskylab.com/eski');
		INSERT INTO mail_tracking_events (queue_id, task_id, kind, link_id, source_class, automated_likely, classifier_version, occurred_at) VALUES
		    ('`+mailAyse+`', '`+mailSend+`', 'open', NULL, 'apple_proxy_likely', true, 1, now() - interval '2 days' + interval '1 minute'),
		    ('`+mailAyse+`', '`+mailSend+`', 'click', 31, 'browser', false, 1, now() - interval '2 days' + interval '2 hours'),
		    ('`+mailAyse+`', '`+mailSend+`', 'open', NULL, 'browser', false, 1, now() - interval '2 days' + interval '1 hour'),
		    ('`+mailEda+`', '`+mailOldSend+`', 'open', NULL, 'browser', false, 1, now() - interval '99 days'),
		    ('`+mailEda+`', '`+mailOldSend+`', 'click', 32, 'browser', false, 1, now() - interval '99 days'),
		    ('`+mailGul+`', '`+mailClosed+`', 'open', NULL, 'browser', false, 1, now() - interval '4 days'),
		    ('`+mailHale+`', '`+mailLong+`', 'open', NULL, 'browser', false, 1, now() - interval '99 days'),
		    ('`+mailIpek+`', '`+mailLong+`', 'click', 33, 'browser', false, 1, now() - interval '9 days');
		INSERT INTO mail_bounces (queue_id, source, kind, action, status, smtp_code, recipient_matched, ndr_id_sha256, received_at) VALUES
		    ('`+mailBora+`', 'dsn', 'delay', 'delayed', '4.4.7', NULL, true, encode(sha256('ndr-1'::bytea), 'hex'), now() - interval '2 days' + interval '10 minutes'),
		    ('`+mailBora+`', 'dsn', 'hard', 'failed', '5.1.1', 550, true, encode(sha256('ndr-2'::bytea), 'hex'), now() - interval '2 days' + interval '20 minutes');
		INSERT INTO mail_suppressions (address, source, reason_code, first_seen, last_seen, last_queue_id) VALUES
		    ('bora@example.com', 'dsn', '5.1.1', now() - interval '2 days' + interval '20 minutes', now() - interval '2 days' + interval '20 minutes', '`+mailBora+`');
		INSERT INTO sent_content_views (task_id, queue_item_id, actor_sub, actor_name, masked_by, masked_variables, created_at) VALUES
		    ('`+mailSend+`', '`+mailAyse+`', 'dk-sub', 'Denetim Kurulu', 'none', '{}', now() - interval '1 day');`); err != nil {
		t.Fatal(err)
	}
	store := database.NewStore(postgres.Pool)
	app := fiber.New(fiber.Config{ErrorHandler: errorHandler})
	api := app.Group("/v1")
	api.Use(func(c fiber.Ctx) error {
		c.Locals("user_id", historyReader)
		c.Locals("user_name", "Deniz Okur")
		c.Locals("roles", roles)
		return c.Next()
	})
	auth := middlewares.NewAuthMiddleware("skynotify", "http://keycloak.invalid/realms/skylab", middlewares.AudienceOff)
	registerMailTaskRoutes(api, auth, handlers.NewMailHandler(store, idleMailer{}, noGroups{}, handlers.WithMessageIDDomain("mail.example.test")))
	return app, store
}

func recipientMailCall(t *testing.T, app *fiber.App, path string, out any) (int, string) {
	t.Helper()
	response, err := app.Test(httptest.NewRequest(fiber.MethodGet, path, nil), fiber.TestConfig{Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	var raw json.RawMessage
	if err := json.NewDecoder(response.Body).Decode(&raw); err != nil {
		t.Fatal(err)
	}
	if out != nil && response.StatusCode < 300 {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	if response.StatusCode < 300 && response.Header.Get(fiber.HeaderCacheControl) != "no-store" {
		t.Errorf("%s is cacheable: Cache-Control %q", path, response.Header.Get(fiber.HeaderCacheControl))
	}
	return response.StatusCode, string(raw)
}

func kindsOf(events []handlers.RecipientMailEvent) string {
	kinds := make([]string, len(events))
	for i, e := range events {
		kinds[i] = e.Kind
	}
	return strings.Join(kinds, ",")
}

// Ayşe's mail: its facts, its Message-ID, and her openings and click in the
// order they happened, an automated one marked, the click with its link; a
// reader without skynotify:audit:read does not see who opened its content.
// The read is recorded, whose (her address's SHA-256) and by whom.
func TestARecipientsMailHasItsEventsInOrder(t *testing.T) {
	app, store := recipientMailApp(t, "skynotify:access", "skynotify:mails:read")

	var mail handlers.RecipientMail
	status, raw := recipientMailCall(t, app, "/v1/mail_tasks/"+mailSend+"/queue/"+mailAyse, &mail)
	if status != 200 {
		t.Fatalf("mail: %d %s", status, raw)
	}
	if mail.ID.String() != mailAyse || mail.TaskID.String() != mailSend || mail.MessageID == nil ||
		*mail.MessageID != "<"+mailAyse+"@mail.example.test>" {
		t.Errorf("ids = %+v", mail)
	}
	if mail.RecipientFullName != "Ayşe Kaya" || mail.RecipientEmail != "ayse@example.com" || mail.Status != "sent" ||
		mail.FailureClass != nil || mail.Attempts != 1 || mail.ManualRetries != 1 || mail.LastFailure == nil ||
		mail.NextAttemptAt != nil || mail.QueuedAt == nil || mail.SentAt == nil || mail.Undelivered || mail.UndeliveredReason != nil || mail.Skipped {
		t.Errorf("delivery = %s", raw)
	}
	if !mail.Tracked || mail.TrackingExpired || mail.TrackingSkipReason != nil {
		t.Errorf("tracking = %s", raw)
	}
	if mail.Content != handlers.ContentAvailable || mail.ContentExpiresAt == nil || mail.Attachments == nil || len(mail.Attachments) != 0 {
		t.Errorf("content = %s", raw)
	}
	if got := kindsOf(mail.Events); got != "queued,sent,open,open,click" {
		t.Fatalf("events = %s, want queued,sent,open,open,click (no content_viewed without audit:read)", got)
	}
	automated, human, click := mail.Events[2], mail.Events[3], mail.Events[4]
	if automated.AutomatedLikely == nil || !*automated.AutomatedLikely || *automated.SourceClass != "apple_proxy_likely" ||
		human.AutomatedLikely == nil || *human.AutomatedLikely || automated.Link != nil {
		t.Errorf("openings = %+v, %+v", automated, human)
	}
	if click.Link == nil || click.Link.ID != 31 || click.Link.Position != 0 || click.Link.URL == nil ||
		*click.Link.URL != "https://yildizskylab.com/haber/eylul" || click.Link.Label == nil || *click.Link.Label != "Haberi oku" ||
		click.Link.LabelSource == nil || *click.Link.LabelSource != "text" || click.Link.Role == nil || *click.Link.Role != "content" {
		t.Errorf("click = %+v", click.Link)
	}
	// The contract's names, null included (the screen reads them).
	for _, field := range []string{`"message_id":`, `"failure_class":null`, `"next_attempt_at":null`, `"tracking_expired":false`,
		`"content":"available"`, `"content_expires_at":`, `"label":"Haberi oku"`, `"label_source":"text"`, `"role":"content"`, `"recipient_sub":null`} {
		if !strings.Contains(raw, field) {
			t.Errorf("the answer lacks %s: %s", field, raw)
		}
	}
	if strings.Contains(raw, "tracking_token") || strings.Contains(raw, "list_unsubscribe") || strings.Contains(raw, "<p>x</p>") {
		t.Errorf("the answer carries a token, a link or the body: %s", raw)
	}

	if n := countOf(t, store, `SELECT count(*) FROM recipient_history_views
		WHERE address_sha256 = encode(sha256('ayse@example.com'::bytea), 'hex') AND actor_sub = '`+historyReader+`'
		  AND actor_name = 'Deniz Okur' AND results = 1`); n != 1 {
		t.Errorf("the read was recorded %d times, want once", n)
	}
}

// DK (skynotify:audit:read beside mails:read) also sees who opened the mail's
// content, in its place among the events.
func TestAnAuditorSeesWhoOpenedTheMailsContent(t *testing.T) {
	app, _ := recipientMailApp(t, "skynotify:access", "skynotify:mails:read", "skynotify:audit:read")
	var mail handlers.RecipientMail
	status, raw := recipientMailCall(t, app, "/v1/mail_tasks/"+mailSend+"/queue/"+mailAyse, &mail)
	if status != 200 {
		t.Fatalf("mail: %d %s", status, raw)
	}
	if got := kindsOf(mail.Events); got != "queued,sent,open,open,click,content_viewed" {
		t.Fatalf("events = %s", got)
	}
	viewed := mail.Events[5]
	if viewed.Actor == nil || viewed.Actor.Name == nil || *viewed.Actor.Name != "Denetim Kurulu" || viewed.MaskedBy == nil || *viewed.MaskedBy != "none" {
		t.Errorf("content_viewed = %+v", viewed)
	}
}

// Bora's mail went out, a delay report came, then a hard bounce, and his
// address was suppressed: each an event with its codes; the mail reads
// undelivered. He was not tracked (no account).
func TestABouncedMailHasItsReportsAndSuppression(t *testing.T) {
	app, _ := recipientMailApp(t, "skynotify:access", "skynotify:mails:read")
	var mail handlers.RecipientMail
	status, raw := recipientMailCall(t, app, "/v1/mail_tasks/"+mailSend+"/queue/"+mailBora, &mail)
	if status != 200 {
		t.Fatalf("mail: %d %s", status, raw)
	}
	if got := kindsOf(mail.Events); got != "queued,sent,bounced,bounced,suppressed" {
		t.Fatalf("events = %s", got)
	}
	delay, hard, suppressed := mail.Events[2], mail.Events[3], mail.Events[4]
	if *delay.BounceKind != "delay" || *delay.Status != "4.4.7" || delay.SMTPCode != nil || *delay.Source != "dsn" {
		t.Errorf("delay = %+v", delay)
	}
	if *hard.BounceKind != "hard" || *hard.Status != "5.1.1" || hard.SMTPCode == nil || *hard.SMTPCode != 550 || !*hard.RecipientMatched {
		t.Errorf("hard bounce = %+v", hard)
	}
	if *suppressed.Source != "dsn" || *suppressed.ReasonCode != "5.1.1" || !suppressed.At.Equal(hard.At) {
		t.Errorf("suppression = %+v", suppressed)
	}
	if !mail.Undelivered || mail.UndeliveredReason == nil || *mail.UndeliveredReason != "no_address" || mail.Tracked || mail.TrackingSkipReason == nil || *mail.TrackingSkipReason != "no_account" || mail.TrackingExpired {
		t.Errorf("mail = %s", raw)
	}
}

// A refusal for another reason than a missing address: the mail did not reach
// Bora either, and says why.
func TestARefusedMailSaysWhy(t *testing.T) {
	for status, want := range map[string]string{"5.2.2": "mailbox_full", "5.7.1": "refused"} {
		t.Run(status, func(t *testing.T) {
			app, store := recipientMailApp(t, "skynotify:access", "skynotify:mails:read")
			if _, err := store.Conn.Exec(context.Background(),
				`UPDATE mail_bounces SET kind = 'soft', status = $2, smtp_code = 552 WHERE queue_id = $1 AND action = 'failed'`, mailBora, status); err != nil {
				t.Fatal(err)
			}
			var mail handlers.RecipientMail
			code, raw := recipientMailCall(t, app, "/v1/mail_tasks/"+mailSend+"/queue/"+mailBora, &mail)
			if code != 200 || !mail.Undelivered || mail.UndeliveredReason == nil || *mail.UndeliveredReason != want {
				t.Errorf("%d %s, want undelivered for %s", code, raw, want)
			}
		})
	}
}

// Cem's address was suppressed before the send: his row was skipped when it
// was queued. Fuat's row was pending when the send was cancelled: skipped at
// the cancellation.
func TestASkippedMailSaysWhyAndWhen(t *testing.T) {
	app, _ := recipientMailApp(t, "skynotify:access", "skynotify:mails:read")
	var cem handlers.RecipientMail
	if status, raw := recipientMailCall(t, app, "/v1/mail_tasks/"+mailSend+"/queue/"+mailCem, &cem); status != 200 ||
		kindsOf(cem.Events) != "queued,skipped" || !cem.Skipped || cem.FailureClass == nil || *cem.FailureClass != "suppressed" ||
		*cem.Events[1].Reason != "suppressed" || !cem.Events[1].At.Equal(*cem.QueuedAt) || cem.SentAt != nil {
		t.Errorf("Cem: %d %s", status, raw)
	}
	var fuat handlers.RecipientMail
	status, raw := recipientMailCall(t, app, "/v1/mail_tasks/"+mailCancel+"/queue/"+mailFuat, &fuat)
	if status != 200 || kindsOf(fuat.Events) != "queued,skipped" || *fuat.Events[1].Reason != "cancelled" ||
		!fuat.Events[1].At.After(*fuat.QueuedAt) || fuat.Tracked {
		t.Errorf("Fuat: %d %s", status, raw)
	}
}

// 90 days after the send's last mail went out, the openings and clicks are
// gone: tracking_expired, and none among the events, even before retention
// deleted them.
func TestAnOldMailsOpeningsAreGone(t *testing.T) {
	app, _ := recipientMailApp(t, "skynotify:access", "skynotify:mails:read")
	var mail handlers.RecipientMail
	status, raw := recipientMailCall(t, app, "/v1/mail_tasks/"+mailOldSend+"/queue/"+mailEda, &mail)
	if status != 200 || !mail.Tracked || !mail.TrackingExpired || kindsOf(mail.Events) != "queued,sent" {
		t.Errorf("old mail: %d %s", status, raw)
	}
}

// Tracking retention closed the send: its openings are gone however recent.
// Hale's mail went out 100 days ago, though İpek's of the same send went 10
// days ago: Hale's openings are gone, as retention deletes them; İpek's click
// shows its link, whose address was erased, as such.
func TestOpeningsGoWithTheSendsAndTheRowsRetention(t *testing.T) {
	app, _ := recipientMailApp(t, "skynotify:access", "skynotify:mails:read")
	var gul, hale, ipek handlers.RecipientMail
	if status, raw := recipientMailCall(t, app, "/v1/mail_tasks/"+mailClosed+"/queue/"+mailGul, &gul); status != 200 ||
		!gul.TrackingExpired || kindsOf(gul.Events) != "queued,sent" {
		t.Errorf("closed send: %d %s", status, raw)
	}
	if status, raw := recipientMailCall(t, app, "/v1/mail_tasks/"+mailLong+"/queue/"+mailHale, &hale); status != 200 ||
		!hale.TrackingExpired || kindsOf(hale.Events) != "queued,sent" {
		t.Errorf("row past 90 days: %d %s", status, raw)
	}
	status, raw := recipientMailCall(t, app, "/v1/mail_tasks/"+mailLong+"/queue/"+mailIpek, &ipek)
	if status != 200 || ipek.TrackingExpired || kindsOf(ipek.Events) != "queued,sent,click" {
		t.Fatalf("row within 90 days: %d %s", status, raw)
	}
	if link := ipek.Events[2].Link; link == nil || link.ID != 33 || link.URL != nil || link.URLClearedReason == nil || *link.URLClearedReason != "erased" {
		t.Errorf("erased link = %+v", link)
	}
}

// A pending row says when it is tried next; a held one (its send paused) has
// no attempt planned.
func TestAPendingMailSaysItsNextAttempt(t *testing.T) {
	app, _ := recipientMailApp(t, "skynotify:access", "skynotify:mails:read")
	var jale, kaan handlers.RecipientMail
	if status, raw := recipientMailCall(t, app, "/v1/mail_tasks/"+mailSend+"/queue/"+mailJale, &jale); status != 200 ||
		jale.Status != "pending" || jale.NextAttemptAt == nil || !jale.NextAttemptAt.After(time.Now()) || kindsOf(jale.Events) != "queued" {
		t.Errorf("pending: %d %s", status, raw)
	}
	if status, raw := recipientMailCall(t, app, "/v1/mail_tasks/"+mailSend+"/queue/"+mailKaan, &kaan); status != 200 ||
		kaan.Status != "pending" || kaan.NextAttemptAt != nil {
		t.Errorf("held: %d %s", status, raw)
	}
}

// An erased recipient's mail reads as Account erasure left it: Silinmiş
// kullanıcı, no address, content unavailable. Its read is still recorded.
func TestAnErasedRecipientsMailReadsAsErased(t *testing.T) {
	app, store := recipientMailApp(t, "skynotify:access", "skynotify:mails:read")
	var mail handlers.RecipientMail
	status, raw := recipientMailCall(t, app, "/v1/mail_tasks/"+mailSend+"/queue/"+mailDeniz, &mail)
	if status != 200 || mail.RecipientFullName != "Silinmiş kullanıcı" || mail.RecipientEmail != "" ||
		mail.Content != handlers.ContentUnavailable || mail.ContentExpiresAt != nil || kindsOf(mail.Events) != "queued,sent" {
		t.Errorf("erased: %d %s", status, raw)
	}
	if n := countOf(t, store, `SELECT count(*) FROM recipient_history_views`); n != 1 {
		t.Errorf("reads recorded = %d, want 1", n)
	}
}

// A Message-ID's row is found with its send; the row of another send, an
// unknown row and what is no UUID are not.
func TestAQueueRowIsFoundWithItsSend(t *testing.T) {
	app, store := recipientMailApp(t, "skynotify:access", "skynotify:mails:read")
	var ref handlers.QueueItemRef
	if status, raw := recipientMailCall(t, app, "/v1/mail_queue/"+mailBora, &ref); status != 200 ||
		ref.ID.String() != mailBora || ref.TaskID.String() != mailSend {
		t.Errorf("lookup: %d %s", status, raw)
	}
	if status, raw := recipientMailCall(t, app, "/v1/mail_queue/50000000-0000-4000-8000-0000000000ff", nil); status != 404 {
		t.Errorf("unknown row: %d %s", status, raw)
	}
	if status, raw := recipientMailCall(t, app, "/v1/mail_queue/not-a-uuid", nil); status != 400 {
		t.Errorf("not a UUID: %d %s", status, raw)
	}
	if status, raw := recipientMailCall(t, app, "/v1/mail_tasks/"+mailOldSend+"/queue/"+mailAyse, nil); status != 404 {
		t.Errorf("a row under another send: %d %s", status, raw)
	}
	if status, raw := recipientMailCall(t, app, "/v1/mail_tasks/"+mailSend+"/queue/not-a-uuid", nil); status != 400 {
		t.Errorf("a row id that is no UUID: %d %s", status, raw)
	}
	if n := countOf(t, store, `SELECT count(*) FROM recipient_history_views`); n != 0 {
		t.Errorf("a lookup or a refused read was recorded (%d)", n)
	}
}

// Without skynotify:mails:read (a sender with mails:write or mails:send, an
// auditor alone, a Team mail Leader with templates:read) neither route answers, and nothing is recorded.
func TestARecipientsMailTakesMailsRead(t *testing.T) {
	for _, roles := range [][]string{
		{"skynotify:access", "skynotify:mails:write"},
		{"skynotify:access", "skynotify:mails:send"},
		{"skynotify:access", "skynotify:audit:read"},
		{"skynotify:access", "skynotify:templates:read"},
	} {
		app, store := recipientMailApp(t, roles...)
		if status, raw := recipientMailCall(t, app, "/v1/mail_tasks/"+mailSend+"/queue/"+mailAyse, nil); status != 403 {
			t.Errorf("%v mail: %d %s", roles, status, raw)
		}
		if status, raw := recipientMailCall(t, app, "/v1/mail_queue/"+mailAyse, nil); status != 403 {
			t.Errorf("%v lookup: %d %s", roles, status, raw)
		}
		if n := countOf(t, store, `SELECT count(*) FROM recipient_history_views`); n != 0 {
			t.Errorf("%v: a refused read was recorded", roles)
		}
	}
}
