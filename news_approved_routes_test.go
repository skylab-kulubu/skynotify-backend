package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/news"
)

// POST /v1/news_sends/approved and GET /v1/news_sends/{id} through the chain
// production registers, on newNewsWorld's database, CMS and core.

const (
	newsService = "0c0c0c0c-0000-4000-8000-0000000000c0"
	approver    = "0c0c0c0c-0000-4000-8000-0000000000a1"
	submitter   = "0c0c0c0c-0000-4000-8000-0000000000a2"
)

// Production's roles of core's service account that matter here, with the
// one this route takes.
var newsServiceRoles = []string{"skynotify:access", handlers.MailsSendRole, handlers.NotificationsSendRole, handlers.ApprovedNewsSendRole}

func approvedSend(slug string, version int, audienceType string, teams ...string) map[string]any {
	body := newsSend(slug, audienceType, teams...)
	maps.Copy(body, map[string]any{"expected_version": version, "approved_in": "core", "approved_by": approver, "requested_by": submitter})
	return body
}

type approvedSent struct {
	newsSent
	replayed, retryAfter string
}

func (w *newsWorld) approve(token, key string, body any) approvedSent {
	w.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		w.t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/v1/news_sends/approved", bytes.NewReader(raw))
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	response, err := w.app.Test(request, fiber.TestConfig{Timeout: 30 * time.Second})
	if err != nil {
		w.t.Fatal(err)
	}
	s := approvedSent{replayed: response.Header.Get("Idempotent-Replayed"), retryAfter: response.Header.Get("Retry-After")}
	s.status = response.StatusCode
	s.raw, _ = io.ReadAll(response.Body)
	if s.status == fiber.StatusCreated {
		err = json.Unmarshal(s.raw, &s.result)
	} else {
		err = json.Unmarshal(s.raw, &s.error)
	}
	if err != nil {
		w.t.Fatalf("decode %s: %v", s.raw, err)
	}
	return s
}

func (w *newsWorld) report(token, id string) (int, handlers.NewsSendReport, string) {
	w.t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/v1/news_sends/"+id, nil)
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := w.app.Test(request, fiber.TestConfig{Timeout: 30 * time.Second})
	if err != nil {
		w.t.Fatal(err)
	}
	raw, _ := io.ReadAll(response.Body)
	var report handlers.NewsSendReport
	if response.StatusCode == fiber.StatusOK {
		if err := json.Unmarshal(raw, &report); err != nil {
			w.t.Fatal(err)
		}
	}
	return response.StatusCode, report, string(raw)
}

func (w *newsWorld) edit(slug string, change func(*news.Record)) {
	w.cms.mu.Lock()
	defer w.cms.mu.Unlock()
	record := w.cms.records[slug]
	change(&record)
	w.cms.records[slug] = record
}

// Only core's service account with its role sends: never a person, whatever
// their roles, nor another service.
func TestOnlyCoreSendsAnApprovedNewsRecord(t *testing.T) {
	w := newNewsWorld(t, true)
	w.seedTemplate()
	body := approvedSend("kayitlar", 3, "members")
	every := append([]string{"skynotify:mails:write", "skynotify:mails:read"}, newsServiceRoles...)
	for name, test := range map[string]struct {
		token, code string
	}{
		"YK":                       {bearer(t, yk, false, announcerRoles...), "server.forbidden"},
		"a person with every role": {bearer(t, yk, false, every...), "auth.service_account_required"},
		"core without the role":    {bearer(t, newsService, true, "skynotify:access", "skynotify:mails:write", handlers.MailsSendRole), "server.forbidden"},
		"another service": {realmToken(t, map[string]any{"sub": newsService, "azp": "forms", "client_id": "forms", "test_roles": every}),
			"server.forbidden"},
	} {
		if s := w.approve(test.token, "k", body); s.status != fiber.StatusForbidden || s.error.Code != test.code {
			t.Errorf("%s: %d %s, want 403 %s", name, s.status, s.raw, test.code)
		}
	}
	if n := w.count(`SELECT count(*) FROM mail_tasks`); n != 0 || len(w.audiences.asked) != 0 {
		t.Fatalf("a refused caller queued %d sends, core asked %d times", n, len(w.audiences.asked))
	}
}

// An approved record goes at once, without Mail onayı, to who core answers
// now, each with their own unsubscribe link; the send says who approved it.
// The same key answers it again, whatever happened to the record since.
func TestAnApprovedNewsRecordGoesOnceUnderItsKey(t *testing.T) {
	w := newNewsWorldReading(t, true, news.ReadMorePages)
	w.seedTemplate()
	page := "https://yildizskylab.com/duyurular/kayitlar"
	link := page + "?utm_source=email&amp;utm_medium=email&amp;utm_campaign=kayitlar"
	w.edit("kayitlar", func(r *news.Record) { r.CanonicalURL = page })
	token := bearer(t, newsService, true, newsServiceRoles...)
	body := approvedSend("kayitlar", 3, "teams", "/UYELER/ARGE/WEBLAB")

	first := w.approve(token, "news:1:v3:a", body)
	if first.status != fiber.StatusCreated || first.replayed != "" || first.result.Queued != 2 || first.result.Source.Version != 3 ||
		first.result.Counts.Skipped.OptedOut != 1 {
		t.Fatalf("first: %d %s", first.status, first.raw)
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1 AND recipient_email = 'mehmet@example.org'
		AND list_unsubscribe_url LIKE '%unsubscribe?t=02' AND body_html LIKE '%href="' || $2 || '"%'`, first.result.ID, link); n != 1 {
		t.Fatal("the row has not its own unsubscribe link and the record's page")
	}
	if n := w.count(`SELECT count(*) FROM mail_approvals`); n != 0 {
		t.Fatalf("the send went through Mail onayı: %d requests", n)
	}

	// The record is archived and core out of reach: the key still answers.
	w.cms.mu.Lock()
	delete(w.cms.records, "kayitlar")
	w.cms.mu.Unlock()
	w.audiences.err = context.DeadlineExceeded
	again := body
	// Published again since, and both accounts erased.
	again["expected_version"], again["approved_by"], again["requested_by"] = 4, "00000000-0000-4000-8000-000000000000", nil
	second := w.approve(token, "news:1:v3:a", again)
	if second.status != fiber.StatusCreated || second.replayed != "true" || !bytes.Equal(second.raw, first.raw) {
		t.Fatalf("again: %d %q %s, want the first answer %s", second.status, second.replayed, second.raw, first.raw)
	}
	other := maps.Clone(body)
	other["subject"] = "Başka konu"
	if s := w.approve(token, "news:1:v3:a", other); s.status != fiber.StatusUnprocessableEntity || s.error.Code != "news_send.idempotency_key_reused" {
		t.Fatalf("the key with another request: %d %s", s.status, s.raw)
	}
	if n := w.count(`SELECT count(*) FROM mail_tasks`); n != 1 {
		t.Fatalf("sends = %d, want 1", n)
	}

	for name, reader := range map[string]string{
		"core":           token,
		"a mails:read":   bearer(t, yk, false, "skynotify:access", handlers.MailsReadRole),
		"its other role": bearer(t, submitter, false, "skynotify:access", handlers.MailsReadRole, handlers.ApprovedNewsSendRole),
	} {
		status, report, raw := w.report(reader, first.result.ID.String())
		if status != fiber.StatusOK || report.Approval == nil {
			t.Fatalf("%s reads: %d %s", name, status, raw)
		}
		if a := *report.Approval; a.ApprovedIn != "core" || a.ApprovedBy != approver || a.RequestedBy == nil || *a.RequestedBy != submitter || a.SelfApproved || a.ExpectedVersion != 3 {
			t.Fatalf("%s: approval = %+v", name, a)
		}
		if report.Status != handlers.SendStatusSending || report.RecipientCounts.Pending != 2 || report.Counts != first.result.Counts || report.Source != first.result.Source {
			t.Fatalf("%s: report = %s", name, raw)
		}
		if strings.Contains(raw, "@") || strings.Contains(raw, "Kayıtlar açıldı") {
			t.Fatalf("%s: the report names a recipient or the content: %s", name, raw)
		}
	}
}

// core reads its own sends only; a direct send has no approval; what is no
// News send, or unknown, is 404.
func TestNewsSendReportIsForWhoReadsSendsAndCoresOwn(t *testing.T) {
	w := newNewsWorld(t, true)
	w.seedTemplate()
	direct := w.post(bearer(t, yk, false, announcerRoles...), newsSend("kayitlar", "members"))
	if direct.status != fiber.StatusCreated {
		t.Fatalf("direct: %d %s", direct.status, direct.raw)
	}
	id := direct.result.ID.String()
	reader := bearer(t, yk, false, "skynotify:access", handlers.MailsReadRole)
	if status, report, raw := w.report(reader, id); status != fiber.StatusOK || report.Approval != nil || !strings.Contains(raw, `"approval":null`) {
		t.Fatalf("a direct send: %d %s", status, raw)
	}
	if status, _, raw := w.report(bearer(t, newsService, true, newsServiceRoles...), id); status != fiber.StatusNotFound {
		t.Fatalf("core reads another's send: %d %s", status, raw)
	}
	if status, _, _ := w.report(bearer(t, yk, false, "skynotify:access", "skynotify:mails:write"), id); status != fiber.StatusForbidden {
		t.Fatalf("without mails:read: %d", status)
	}
	if status, _, _ := w.report(reader, newsService); status != fiber.StatusNotFound {
		t.Fatalf("unknown: %d", status)
	}
	if _, err := w.store.Conn.Exec(context.Background(), `UPDATE mail_tasks SET source_kind = NULL, source_ref = NULL,
		source_version = NULL, source_snapshot = NULL, source_audience = NULL, source_counts = NULL`); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := w.report(reader, id); status != fiber.StatusNotFound {
		t.Fatalf("not a News send: %d", status)
	}
}

// The record's version: an older one is read again and, still older, refused
// for a retry; a newer one goes and says so; an archived one is final.
func TestAnApprovedNewsRecordsVersion(t *testing.T) {
	w := newNewsWorld(t, true)
	w.seedTemplate()
	token := bearer(t, newsService, true, newsServiceRoles...)

	behind := w.approve(token, "k1", approvedSend("kayitlar", 4, "members"))
	if behind.status != fiber.StatusServiceUnavailable || behind.error.Code != "news_send.record_behind" || behind.retryAfter == "" ||
		behind.error.Params["version"] != float64(3) || w.cms.asked != 3 {
		t.Fatalf("behind: %d %s, Retry-After %q, %d reads", behind.status, behind.raw, behind.retryAfter, w.cms.asked)
	}
	if s := w.approve(token, "k2", approvedSend("arsivli", 1, "members")); s.status != fiber.StatusConflict || s.error.Code != "news_send.not_published" {
		t.Fatalf("archived: %d %s", s.status, s.raw)
	}
	if n := w.count(`SELECT count(*) FROM mail_tasks`) + w.count(`SELECT count(*) FROM news_send_approvals`); n != 0 {
		t.Fatalf("a refused send wrote %d rows", n)
	}

	// The CMS catches up while the request waits, two versions on.
	w.cms.mu.Lock()
	w.cms.asked, w.cms.catchUp = 0, func(f *fakeCMS) {
		if f.asked == 2 {
			record := f.records["kayitlar"]
			record.Version = 5
			f.records["kayitlar"] = record
		}
	}
	w.cms.mu.Unlock()
	ahead := w.approve(token, "k1", approvedSend("kayitlar", 4, "members"))
	if ahead.status != fiber.StatusCreated || ahead.replayed != "" || ahead.result.Source.Version != 5 {
		t.Fatalf("ahead: %d %s", ahead.status, ahead.raw)
	}
	if _, report, raw := w.report(token, ahead.result.ID.String()); report.Source.Version != 5 || report.Approval.ExpectedVersion != 4 {
		t.Fatalf("report = %s", raw)
	}
}

// What is refused, nothing written; a retry then succeeds under the same key
// with the audience core answers then.
func TestApprovedNewsSendRefusalsAndRetry(t *testing.T) {
	w := newNewsWorld(t, true)
	w.seedTemplate()
	token := bearer(t, newsService, true, newsServiceRoles...)
	with := func(change map[string]any) map[string]any {
		body := approvedSend("kayitlar", 3, "members")
		maps.Copy(body, change)
		return body
	}
	for name, test := range map[string]struct {
		key    string
		body   map[string]any
		status int
		code   string
	}{
		"no key":              {"", with(nil), fiber.StatusBadRequest, "news_send.idempotency_key_required"},
		"no statement":        {"k", with(map[string]any{"commercial_content_absent": false}), fiber.StatusBadRequest, "news_send.commercial_statement_required"},
		"no expected version": {"k", with(map[string]any{"expected_version": 0}), fiber.StatusBadRequest, "validation.error"},
		"approved elsewhere":  {"k", with(map[string]any{"approved_in": "skynotify"}), fiber.StatusBadRequest, "validation.error"},
		"no approver":         {"k", with(map[string]any{"approved_by": nil}), fiber.StatusBadRequest, "validation.error"},
		"members with teams":  {"k", approvedSend("kayitlar", 3, "members", "/UYELER/ARGE/WEBLAB"), fiber.StatusBadRequest, "news_send.teams_invalid"},
		"a time":              {"k", with(map[string]any{"scheduled_at": time.Now().Add(time.Hour)}), fiber.StatusConflict, "schedule.not_supported"},
		"a file":              {"k", with(map[string]any{"attachments": []any{map[string]any{"filename": "a.pdf", "content_type": "application/pdf", "content": "JVBERg=="}}}), fiber.StatusBadRequest, "attachment.not_allowed"},
		"private record":      {"k", approvedSend("ozel", 1, "teams", "/UYELER/ARGE/WEBLAB"), fiber.StatusConflict, "news_send.private_record"},
		"nobody":              {"k", approvedSend("kayitlar", 3, "teams", "/UYELER/BOS"), fiber.StatusUnprocessableEntity, "news_send.no_recipients"},
	} {
		if s := w.approve(token, test.key, test.body); s.status != test.status || s.error.Code != test.code {
			t.Errorf("%s: %d %s, want %d %s", name, s.status, s.raw, test.status, test.code)
		}
	}
	w.audiences.err = context.DeadlineExceeded
	if s := w.approve(token, "k", with(nil)); s.status != fiber.StatusServiceUnavailable || s.error.Code != "news_send.audience_unavailable" {
		t.Errorf("core down: %d %s", s.status, s.raw)
	}
	if n := w.count(`SELECT count(*) FROM mail_tasks`) + w.count(`SELECT count(*) FROM mail_queue`) + w.count(`SELECT count(*) FROM news_send_approvals`); n != 0 {
		t.Fatalf("a refused send wrote %d rows", n)
	}

	// One person left the audience before the retry: core is asked again.
	w.audiences.mu.Lock()
	w.audiences.err = nil
	members := w.audiences.answers["members"]
	members.People = members.People[1:]
	w.audiences.answers["members"] = members
	w.audiences.mu.Unlock()
	if s := w.approve(token, "k", with(map[string]any{"requested_by": nil})); s.status != fiber.StatusCreated || s.result.Queued != 2 {
		t.Fatalf("the retry: %d %s", s.status, s.raw)
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE recipient_email = 'ayse@example.org'`); n != 0 {
		t.Fatal("the audience was not resolved at the send")
	}
	if s := w.approve(token, "k2", with(nil)); s.status != fiber.StatusConflict || s.error.Code != "news_send.already_sent" {
		t.Fatalf("the audience again under another key: %d %s", s.status, s.raw)
	}

	off := newNewsWorld(t, false)
	if s := off.approve(token, "k", with(nil)); s.status != fiber.StatusServiceUnavailable || s.error.Code != "news_send.not_enabled" {
		t.Fatalf("off: %d %s", s.status, s.raw)
	}
}

// An approved send has no inbox channel, on or off: one that asks for it is
// refused, or a send for the inbox alone would mail its whole audience.
func TestAnApprovedNewsSendRefusesTheInbox(t *testing.T) {
	for _, on := range []bool{false, true} {
		w := newNewsWorld(t, true, func(o *handlers.NewsSendOptions) { o.Inbox = on })
		w.seedTemplate()
		token := bearer(t, newsService, true, newsServiceRoles...)
		for name, asked := range map[string]map[string]any{
			"the inbox alone": {"channels": []string{"inbox"}},
			"beside the mail": {"channels": []string{"email", "inbox"}},
			"its text":        {"inbox": map[string]any{"title": "Kısa başlık"}},
		} {
			body := approvedSend("kayitlar", 3, "members")
			maps.Copy(body, asked)
			if s := w.approve(token, "k", body); s.status != fiber.StatusBadRequest || s.error.Code != "send.inbox_not_supported" {
				t.Errorf("channel on %v, %s: %d %s", on, name, s.status, s.raw)
			}
		}
		if n := w.count(`SELECT count(*) FROM mail_tasks`) + w.count(`SELECT count(*) FROM news_send_approvals`); n != 0 {
			t.Fatalf("channel on %v: a refused send wrote %d rows", on, n)
		}
		body := approvedSend("kayitlar", 3, "members")
		body["channels"] = []string{"email"}
		if s := w.approve(token, "k", body); s.status != fiber.StatusCreated || s.result.Queued != 3 || s.result.InboxCounts != nil {
			t.Errorf("channel on %v, mail alone: %d %s", on, s.status, s.raw)
		}
	}
}

// Six requests at once under one key make one send, and all get its answer.
func TestApprovedNewsSendIsOnceUnderConcurrentRequests(t *testing.T) {
	w := newNewsWorld(t, true)
	w.seedTemplate()
	token := bearer(t, newsService, true, newsServiceRoles...)
	answers := make([]approvedSent, 6)
	var wait sync.WaitGroup
	for i := range answers {
		wait.Go(func() { answers[i] = w.approve(token, "k", approvedSend("kayitlar", 3, "members")) })
	}
	wait.Wait()
	fresh := 0
	for _, s := range answers {
		if s.status != fiber.StatusCreated || s.result.ID != answers[0].result.ID {
			t.Fatalf("%d %s, want 201 and send %s", s.status, s.raw, answers[0].result.ID)
		}
		if s.replayed == "" {
			fresh++
		}
	}
	if n := w.count(`SELECT count(*) FROM mail_tasks`); n != 1 || fresh != 1 {
		t.Fatalf("%d sends, %d first answers, want one of each", n, fresh)
	}
}

// Who already got the record at an old address does not get it again at a new
// one: an approved send queues by the same rule as a person's.
func TestAnApprovedNewsSendLeavesOutWhoGotTheRecordAtAnOldAddress(t *testing.T) {
	w := newNewsWorld(t, true)
	w.seedTemplate()
	token := bearer(t, newsService, true, newsServiceRoles...)
	if s := w.approve(token, "k1", approvedSend("kayitlar", 3, "teams", "/UYELER/ARGE/WEBLAB")); s.status != fiber.StatusCreated {
		t.Fatalf("the team: %d %s", s.status, s.raw)
	}
	if _, err := w.store.Conn.Exec(context.Background(), `UPDATE mail_queue SET status = 'sent', sent_at = now()`); err != nil {
		t.Fatal(err)
	}
	w.audiences.mu.Lock()
	w.audiences.answers["members"].People[0].Email = "ayse.yeni@example.org"
	w.audiences.mu.Unlock()
	if s := w.approve(token, "k2", approvedSend("kayitlar", 3, "members")); s.status != fiber.StatusCreated || s.result.Queued != 1 || s.result.Counts.AlreadyReceived != 2 {
		t.Fatalf("every Member: %d %s", s.status, s.raw)
	}
}

// A summary opens the record's own page once the site has News pages; until
// then it goes as the whole text, the answer says so, and the link is the
// site's home page.
func TestAnApprovedSummaryGoesWholeUntilTheSiteHasNewsPages(t *testing.T) {
	page, tags := "https://yildizskylab.com/duyurular/kayitlar", "?utm_source=email&amp;utm_medium=email&amp;utm_campaign=kayitlar"
	for mode, want := range map[string]struct {
		format, link string
		body         bool
	}{
		news.ReadMoreHome:  {news.FormatFull, "https://yildizskylab.com/" + tags, true},
		news.ReadMorePages: {news.FormatSummary, page + tags, false},
	} {
		w := newNewsWorldReading(t, true, mode)
		w.seedTemplate()
		w.edit("kayitlar", func(r *news.Record) { r.CanonicalURL, r.Body = page, "Yalnız gövdede" })
		body := approvedSend("kayitlar", 3, "members")
		body["format"] = news.FormatSummary
		s := w.approve(bearer(t, newsService, true, newsServiceRoles...), "k", body)
		if s.status != fiber.StatusCreated || s.result.Format != want.format {
			t.Fatalf("%s: %d %s, want format %s", mode, s.status, s.raw, want.format)
		}
		if n := w.count(`SELECT count(*) FROM mail_queue WHERE body_html LIKE '%href="' || $1 || '"%'
			AND (body_html LIKE '%Yalnız gövdede%') = $2`, want.link, want.body); n != s.result.Queued {
			t.Errorf("%s: %d of %d mails link to %s, whole text %v", mode, n, s.result.Queued, want.link, want.body)
		}
	}
}

// The send's history names core as a service without asking Keycloak.
func TestAnApprovedNewsSendsHistoryNamesAService(t *testing.T) {
	w := newNewsWorld(t, true)
	w.seedTemplate()
	sent := w.approve(bearer(t, newsService, true, newsServiceRoles...), "k", approvedSend("kayitlar", 3, "members"))
	request := httptest.NewRequest(http.MethodGet, "/v1/mail_tasks/"+sent.result.ID.String()+"/events", nil)
	request.Header.Set("Authorization", "Bearer "+bearer(t, yk, false, "skynotify:access", handlers.MailsReadRole))
	response, err := w.app.Test(request, fiber.TestConfig{Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	var events []handlers.MailTaskEvent
	if err := json.NewDecoder(response.Body).Decode(&events); err != nil || len(events) == 0 {
		t.Fatalf("%d %v", response.StatusCode, err)
	}
	if e := events[0]; e.Kind != handlers.SendEventCreated || e.Actor == nil || e.Actor.Kind != handlers.SendActorService {
		t.Fatalf("created: %+v", events[0].Actor)
	}
}
