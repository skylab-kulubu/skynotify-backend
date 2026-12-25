package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/internal/tracking"
	"github.com/skylab-kulubu/skynotify-backend/pkg/validator"
)

// GET /v1/news_sends?slug= through the chain production registers, on
// newNewsWorld's database.

const resultsMailbox = "bilgi@bildirim.example.org"

type resultsWorld struct {
	*newsWorld
	results *fiber.App
	reader  string
}

func newResultsWorld(t *testing.T) *resultsWorld {
	t.Helper()
	w := newNewsWorld(t, true)
	w.seedTemplate()
	app := fiber.New(fiber.Config{ErrorHandler: errorHandler, StructValidator: validator.NewStructValidator()})
	auth := middlewares.NewAuthMiddleware("skynotify", newsUserinfo(t), middlewares.AudienceOff)
	registerNewsResultsRoutes(protectedAPI(app, auth, nil), auth, handlers.NewNewsResultsHandler(w.store, []string{resultsMailbox}))
	return &resultsWorld{newsWorld: w, results: app, reader: bearer(t, yk, false, "skynotify:access", handlers.MailsReadRole)}
}

func (w *resultsWorld) exec(sql string, args ...any) {
	w.t.Helper()
	if _, err := w.store.Conn.Exec(context.Background(), sql, args...); err != nil {
		w.t.Fatalf("%v\n%s", err, sql)
	}
}

func (w *resultsWorld) ask(token, query string) (int, string) {
	w.t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/v1/news_sends"+query, nil)
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := w.results.Test(request, fiber.TestConfig{Timeout: 30 * time.Second})
	if err != nil {
		w.t.Fatal(err)
	}
	raw, _ := io.ReadAll(response.Body)
	if response.StatusCode == fiber.StatusOK && response.Header.Get("Cache-Control") != "no-store" {
		w.t.Errorf("Cache-Control %q", response.Header.Get("Cache-Control"))
	}
	return response.StatusCode, string(raw)
}

// expect compares the answer to the record's slug as JSON, its
// tracking_open_until apart: the time itself is returned.
func (w *resultsWorld) expect(stage, slug, want string) *time.Time {
	w.t.Helper()
	status, raw := w.ask(w.reader, "?slug="+url.QueryEscape(slug))
	if status != fiber.StatusOK {
		w.t.Fatalf("%s: %d %s", stage, status, raw)
	}
	var until struct {
		At *time.Time `json:"tracking_open_until"`
	}
	var got, wanted map[string]any
	for text, into := range map[string]any{raw: &got, want: &wanted} {
		if err := json.Unmarshal([]byte(text), into); err != nil {
			w.t.Fatalf("%s: decode %s: %v", stage, text, err)
		}
	}
	if err := json.Unmarshal([]byte(raw), &until); err != nil {
		w.t.Fatal(err)
	}
	if _, ok := got["tracking_open_until"]; !ok || len(got) != len(wanted)+1 {
		w.t.Errorf("%s: fields of %s, want the ones of %s and tracking_open_until", stage, raw, want)
	}
	for field, value := range wanted {
		if got[field] != value {
			w.t.Errorf("%s: %s = %v, want %v (%s)", stage, field, got[field], value, raw)
		}
	}
	return until.At
}

// bothSends sends the record from core to a team (Ayşe, Mehmet), then by hand
// to every Member (Zeynep: the other two got it).
func (w *resultsWorld) bothSends() (fromCore, byHand uuid.UUID) {
	w.t.Helper()
	first := w.approve(bearer(w.t, newsService, true, newsServiceRoles...), "k", approvedSend("kayitlar", 3, "teams", "/UYELER/ARGE/WEBLAB"))
	if first.status != fiber.StatusCreated {
		w.t.Fatalf("core's send: %d %s", first.status, first.raw)
	}
	second := w.post(bearer(w.t, yk, false, announcerRoles...), newsSend("kayitlar", "members"))
	if second.status != fiber.StatusCreated || second.result.Queued != 1 {
		w.t.Fatalf("the send by hand: %d %s", second.status, second.raw)
	}
	return first.result.ID, second.result.ID
}

// track makes a send a tracked one whose mails went out before ago, with two
// links: the mail's own (first) and the theme's.
func (w *resultsWorld) track(task uuid.UUID, ago string, links byte) {
	w.t.Helper()
	w.exec(`UPDATE mail_tasks SET tracking_requested = true WHERE id = $1`, task)
	w.exec(`UPDATE mail_queue SET status = 'sent', sent_at = now() - $2::text::interval, tracking_token = decode(md5(id::text), 'hex'), tracking_skip_reason = NULL WHERE task_id = $1`, task, ago)
	w.exec(`INSERT INTO mail_task_links (task_id, link_token, url, position, role) VALUES
		($1, $2, 'https://yildizskylab.com/haber/kayitlar', 0, 'content'),
		($1, $3, 'https://yildizskylab.com/', 1, 'system')`, task, []byte{links, 0, 0, 0, 0, 0, 0, 1}, []byte{links, 0, 0, 0, 0, 0, 0, 2})
}

// event records an opening (position -1) or a click on the link at position.
func (w *resultsWorld) event(email string, position int, automated bool) {
	w.t.Helper()
	w.exec(`INSERT INTO mail_tracking_events (queue_id, task_id, kind, link_id, source_class, automated_likely, classifier_version)
		SELECT q.id, q.task_id, CASE WHEN $2::int < 0 THEN 'open' ELSE 'click' END,
		       (SELECT l.id FROM mail_task_links l WHERE l.task_id = q.task_id AND l.position = $2::int),
		       CASE WHEN $3::boolean THEN 'scanner_likely' ELSE 'browser' END, $3::boolean, 1
		FROM mail_queue q WHERE q.recipient_email = $1 AND q.source_ref = 'news:kayitlar'`, email, position, automated)
}

// erase leaves a sent row as Account erasure does: its token closed, its
// events deleted, its address emptied.
func (w *resultsWorld) erase(email string) {
	w.t.Helper()
	w.exec(`DELETE FROM mail_tracking_events e USING mail_queue q WHERE q.id = e.queue_id AND q.recipient_email = $1`, email)
	w.exec(`UPDATE mail_queue SET tracking_token = NULL, tracking_disabled_at = now(), recipient_sub = NULL,
		recipient_email = '' WHERE recipient_email = $1`, email)
}

func TestNewsResultsAddEverySendOfTheRecordOnce(t *testing.T) {
	w := newResultsWorld(t)
	fromCore, byHand := w.bothSends()
	// Nothing went out yet; no send is tracked, and no bounce reader has read.
	if until := w.expect("queued", "kayitlar", `{"sends":2,"recipients":3,"sent":0,"undelivered":null,"tracked":null,"openers":null,"clickers":null,"settled":false}`); until != nil {
		t.Errorf("untracked until %v", until)
	}

	w.exec(`INSERT INTO mail_bounce_reader_state (mailbox, mode, last_read_at, records_since) VALUES ($1, 'on', now(), now() - interval '200 days')`, resultsMailbox)
	w.exec(`UPDATE mail_queue SET status = 'sent', sent_at = now() - interval '3 days'`)
	w.exec(`INSERT INTO mail_bounces (queue_id, source, kind, action, status, smtp_code, recipient_matched, ndr_id_sha256, received_at)
		SELECT id, 'dsn', kind, 'failed', '5.1.10', 550, true, encode(sha256((kind || id)::bytea), 'hex'), now()
		FROM mail_queue, unnest(ARRAY['hard', 'soft']) AS kind WHERE recipient_email = 'zeynep@example.org' OR kind = 'soft'`)
	w.expect("untracked", "kayitlar", `{"sends":2,"recipients":3,"sent":3,"undelivered":1,"tracked":null,"openers":null,"clickers":null,"settled":true}`)

	// core's send tracked and never clicked: a real 0. The untracked one is in
	// no tracked count.
	w.track(fromCore, "3 days", 1)
	until := w.expect("one tracked", "kayitlar", `{"sends":2,"recipients":3,"sent":3,"undelivered":1,"tracked":2,"openers":0,"clickers":0,"settled":true}`)
	if want := time.Now().AddDate(0, 0, 87); until == nil || until.Sub(want).Abs() > 2*time.Hour {
		t.Errorf("tracking_open_until %v, want about %v", until, want)
	}

	// Both tracked. Ayşe clicked the mail's link twice; Mehmet's scanner did,
	// and a scanner opened it; Zeynep clicked the theme's link only.
	w.track(byHand, "1 day", 2)
	w.event("ayse@example.org", 0, false)
	w.event("ayse@example.org", 0, false)
	w.event("mehmet@example.org", 0, true)
	w.event("mehmet@example.org", -1, true)
	w.event("zeynep@example.org", 1, false)
	w.expect("both tracked", "kayitlar", `{"sends":2,"recipients":3,"sent":3,"undelivered":1,"tracked":3,"openers":2,"clickers":1,"settled":true}`)

	// Ayşe's account is erased: out of all three counts.
	w.erase("ayse@example.org")
	w.expect("one erased", "kayitlar", `{"sends":2,"recipients":3,"sent":3,"undelivered":1,"tracked":2,"openers":1,"clickers":0,"settled":true}`)

	// A send whose links have no role: its clicks are not known.
	w.exec(`UPDATE mail_task_links SET role = NULL WHERE task_id = $1`, byHand)
	w.expect("unnamed links", "kayitlar", `{"sends":2,"recipients":3,"sent":3,"undelivered":1,"tracked":2,"openers":1,"clickers":null,"settled":true}`)

	// The first tracked mail reaches 90 days: the three counts go together.
	w.exec(`UPDATE mail_queue SET sent_at = now() - interval '90 days' WHERE task_id = $1`, fromCore)
	if until := w.expect("90 days", "kayitlar", `{"sends":2,"recipients":3,"sent":3,"undelivered":1,"tracked":null,"openers":null,"clickers":null,"settled":true}`); until != nil {
		t.Errorf("past until %v", until)
	}
	// An untracked send that old has no events to lose.
	w.exec(`UPDATE mail_tasks SET tracking_requested = false WHERE id = $1`, fromCore)
	w.expect("old untracked", "kayitlar", `{"sends":2,"recipients":3,"sent":3,"undelivered":1,"tracked":1,"openers":1,"clickers":null,"settled":true}`)

	// Everyone tracked is erased: the tracked mail went out, and a real 0 is left.
	// (idx_mail_queue_news_once takes one emptied address: Ayşe's row, untracked
	// by now, gets another.)
	w.exec(`UPDATE mail_queue SET recipient_email = 'eski@example.org' WHERE recipient_email = ''`)
	w.erase("zeynep@example.org")
	w.expect("all erased", "kayitlar", `{"sends":2,"recipients":3,"sent":3,"undelivered":1,"tracked":0,"openers":0,"clickers":null,"settled":true}`)

	w.expect("unknown", "yok-boyle-haber", `{"sends":0,"recipients":0,"sent":0,"undelivered":0,"tracked":null,"openers":null,"clickers":null,"settled":true}`)
}

// Tracking off as a mail goes out, or its data purged: what came of the mail
// is not known, which is null and not 0.
func TestNewsResultsDoNotKnowClosedTracking(t *testing.T) {
	const unknown = `{"sends":2,"recipients":3,"sent":%d,"undelivered":null,"tracked":null,"openers":null,"clickers":null,"settled":%t}`
	ctx := context.Background()

	w := newResultsWorld(t)
	fromCore, byHand := w.bothSends()
	w.exec(`UPDATE mail_tasks SET tracking_requested = true`)
	w.expect("tracked, none out", "kayitlar", fmt.Sprintf(unknown, 0, false))
	w.track(fromCore, "1 day", 1)
	w.track(byHand, "1 day", 2)
	var row uuid.UUID
	if err := w.store.Conn.QueryRow(ctx, `SELECT id FROM mail_queue WHERE recipient_email = 'zeynep@example.org'`).Scan(&row); err != nil {
		t.Fatal(err)
	}
	if n, err := w.store.CloseQueueTrackingFlagOff(ctx, row); err != nil || n != 1 {
		t.Fatalf("flag off: %d, %v", n, err)
	}
	if until := w.expect("one went out with tracking off", "kayitlar", fmt.Sprintf(unknown, 3, true)); until != nil {
		t.Errorf("flag off until %v", until)
	}

	w = newResultsWorld(t)
	fromCore, _ = w.bothSends()
	w.track(fromCore, "1 day", 1)
	w.event("ayse@example.org", 0, false)
	if _, err := w.store.RunTrackingRetention(ctx, database.TrackingRetentionOptions{Mode: tracking.RetentionPurge}); err != nil {
		t.Fatal(err)
	}
	if until := w.expect("purged", "kayitlar", fmt.Sprintf(unknown, 2, false)); until != nil {
		t.Errorf("purged until %v", until)
	}
}

// A cancelled send's people get the record from a later send: they are counted
// there only. A send that waits for its time leaves the record unsettled.
func TestNewsResultsLeaveOutWhoALaterSendReaches(t *testing.T) {
	w := newResultsWorld(t)
	fromCore, _ := w.bothSends()
	w.exec(`UPDATE mail_queue SET status = 'sent', sent_at = now() WHERE task_id <> $1 OR recipient_email = 'ayse@example.org'`, fromCore)
	w.exec(`UPDATE mail_tasks SET cancelled_at = now(), cancelled_by = $2 WHERE id = $1`, fromCore, yk)
	if n, err := w.store.CancelPendingRows(context.Background(), &fromCore); err != nil || n != 1 {
		t.Fatalf("cancel: %d, %v", n, err)
	}
	w.expect("one cancelled", "kayitlar", `{"sends":2,"recipients":2,"sent":2,"undelivered":null,"tracked":null,"openers":null,"clickers":null,"settled":true}`)

	again := w.post(bearer(t, yk, false, announcerRoles...), newsSend("kayitlar", "teams", "/UYELER/ARGE/WEBLAB"))
	if again.status != fiber.StatusCreated || again.result.Queued != 1 {
		t.Fatalf("again: %d %s", again.status, again.raw)
	}
	w.exec(`UPDATE mail_queue SET status = 'sent', sent_at = now() WHERE task_id = $1`, again.result.ID)
	w.expect("sent again", "kayitlar", `{"sends":3,"recipients":3,"sent":3,"undelivered":null,"tracked":null,"openers":null,"clickers":null,"settled":true}`)

	w.exec(`UPDATE mail_tasks SET schedule_state = 'scheduled', scheduled_at = now() + interval '1 day', schedule_due_at = now() + interval '1 day' WHERE id = $1`, again.result.ID)
	w.exec(`DELETE FROM mail_queue WHERE task_id = $1`, again.result.ID)
	w.expect("one waits for its time", "kayitlar", `{"sends":2,"recipients":2,"sent":2,"undelivered":null,"tracked":null,"openers":null,"clickers":null,"settled":false}`)
}

func TestNewsResultsAreForReadersAndCore(t *testing.T) {
	w := newResultsWorld(t)
	w.bothSends()
	for name, token := range map[string]string{
		"a reader": w.reader,
		"core":     bearer(t, newsService, true, newsServiceRoles...),
	} {
		if status, raw := w.ask(token, "?slug=kayitlar"); status != fiber.StatusOK || !strings.Contains(raw, `"sends":2`) || strings.Contains(raw, "@") {
			t.Errorf("%s: %d %s", name, status, raw)
		}
	}
	for name, refused := range map[string]struct{ token, code string }{
		"a person without a role":          {bearer(t, yk, false, "skynotify:access"), "server.forbidden"},
		"who sends and does not read":      {bearer(t, yk, false, announcerRoles...), "server.forbidden"},
		"a person with core's role":        {bearer(t, yk, false, newsServiceRoles...), "auth.service_account_required"},
		"core without its role":            {bearer(t, newsService, true, coreRoles...), "server.forbidden"},
		"another service with core's role": {realmToken(t, map[string]any{"sub": newsService, "azp": "forms", "client_id": "forms", "test_roles": newsServiceRoles}), "server.forbidden"},
	} {
		if status, raw := w.ask(refused.token, "?slug=kayitlar"); status != fiber.StatusForbidden || !strings.Contains(raw, refused.code) {
			t.Errorf("%s: %d %s, want 403 %s", name, status, raw, refused.code)
		}
	}
	for query, code := range map[string]string{
		"": "required", "?slug=": "required", "?slug=" + strings.Repeat("a", 201): "invalid", "?slug=a%00b": "invalid", "?slug=%ff": "invalid",
	} {
		if status, raw := w.ask(w.reader, query); status != fiber.StatusBadRequest || !strings.Contains(raw, "validation.error") || !strings.Contains(raw, `"`+code+`"`) {
			t.Errorf("%q: %d %s, want 400 %s", query, status, raw, code)
		}
	}
}
