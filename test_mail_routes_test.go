package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/pkg/validator"
)

// POST /v1/mail_tasks/test through the routes production registers, on the
// real stores and queue. No dispatcher runs.

const testMailPath = "/v1/mail_tasks/test"

func (w *approvalWorld) testSend(recipients ...string) map[string]any {
	send := with(w.listSend(), map[string]any{"recipients": recipients,
		"sample_recipient": map[string]any{"full_name": "Örnek Alıcı", "email": "ornek@example.com"}})
	delete(send, "mail_list_id")
	return send
}

type testMailFailure struct {
	Code   string         `json:"code"`
	Params map[string]any `json:"params"`
}

// Who may send a mail to people sends a test, with the send's own purpose and
// to at most five addresses. The answer says what became of each by its place
// and repeats no address, and neither does a refusal or the log.
func TestWhoSendsToPeopleSendsATestMail(t *testing.T) {
	var logs bytes.Buffer
	previous := log.Logger
	log.Logger = zerolog.New(&logs)
	t.Cleanup(func() { log.Logger = previous })
	w := newFormSourceWorld(t, purposesOn())
	if _, err := w.store.Conn.Exec(context.Background(), `INSERT INTO mail_suppressions (address, source, reason_code) VALUES ('engelli@example.com', 'dsn', '5.1.10')`); err != nil {
		t.Fatal(err)
	}

	for _, who := range []string{"yusuf", "source-single-sender"} {
		var sent handlers.TestMail
		status, raw := w.call(who, http.MethodPost, testMailPath, w.testSend("deneme@example.com", "engelli@example.com"), &sent)
		if status != fiber.StatusCreated || sent.Queued != 1 || sent.Remaining != mailer.TestMailsPerHour-1 || len(sent.Recipients) != 2 ||
			!sent.Recipients[0].Queued || sent.Recipients[0].SkipReason != nil || sent.Recipients[1].Queued || str(sent.Recipients[1].SkipReason) != "suppressed" {
			t.Errorf("%s: %d %s", who, status, raw)
		}
		if strings.Contains(string(raw), "@") {
			t.Errorf("the answer names an address: %s", raw)
		}
	}
	for _, who := range []string{"elif", "baska", "fatih", "dk"} {
		if status, raw := w.call(who, http.MethodPost, testMailPath, w.testSend("deneme@example.com"), nil); status != fiber.StatusForbidden {
			t.Errorf("%s, who sends to nobody: %d %s", who, status, raw)
		}
	}
	var subject, html, purpose string
	if err := w.store.Conn.QueryRow(context.Background(), `
		SELECT q.subject, q.body_html, t.purpose FROM mail_queue q JOIN mail_tasks t ON t.id = q.task_id
		WHERE q.recipient_email = 'deneme@example.com' LIMIT 1`).Scan(&subject, &html, &purpose); err != nil {
		t.Fatal(err)
	}
	if subject != "[TEST] GECEKODU başvuruları açıldı" || !strings.Contains(html, "<p>Örnek Alıcı</p>") || purpose != "duyuru" {
		t.Errorf("the mail %q %q %s, want the sample recipient's, a duyuru by default", subject, html, purpose)
	}

	six := []string{"a@example.com", "b@example.com", "c@example.com", "d@example.com", "e@example.com", "f@example.com"}
	promotional := with(w.testSend("a@example.com"), map[string]any{"purpose": "duyuru", "category": "club:duyuru", "commercial_content_absent": false})
	for name, c := range map[string]struct {
		body   any
		status int
		code   string
	}{
		"six addresses":   {w.testSend(six...), fiber.StatusBadRequest, "validation.error"},
		"none":            {w.testSend(), fiber.StatusBadRequest, "validation.error"},
		"no address":      {w.testSend("gizli-adres"), fiber.StatusBadRequest, "validation.error"},
		"no template":     {with(w.testSend("a@example.com"), map[string]any{"template_id": uuid.NewString()}), fiber.StatusNotFound, "server.not_found"},
		"no such version": {with(w.testSend("a@example.com"), map[string]any{"template_version_id": uuid.NewString()}), fiber.StatusNotFound, "mail_test.version_unavailable"},
		"promotional off": {promotional, fiber.StatusBadRequest, "mail_task.commercial_content_not_allowed"},
	} {
		var failure testMailFailure
		if status, raw := w.call("yusuf", http.MethodPost, testMailPath, c.body, &failure); status != c.status || failure.Code != c.code ||
			strings.Contains(string(raw), "gizli-adres") || strings.Contains(string(raw), "@") {
			t.Errorf("%s: %d %s, want %d %s and no address", name, status, raw, c.status, c.code)
		}
	}
	if strings.Contains(logs.String(), "example.com") || strings.Contains(logs.String(), "gizli-adres") {
		t.Errorf("the log names an address:\n%s", logs.String())
	}
}

// A service sends no test mail.
func TestAServiceSendsNoTestMail(t *testing.T) {
	w := newApprovalWorldWithPool(t, 0)
	app := fiber.New(fiber.Config{ErrorHandler: errorHandler, StructValidator: validator.NewStructValidator()})
	auth := middlewares.NewAuthMiddleware("skynotify", claimsUserinfo(t), middlewares.AudienceOff)
	registerMailTaskRoutes(protectedAPI(app, auth, nil), auth, handlers.NewMailHandler(w.store, w.mail, w.directory))
	body, err := json.Marshal(w.testSend("deneme@example.com"))
	if err != nil {
		t.Fatal(err)
	}
	for _, service := range []bool{true, false} {
		request := httptest.NewRequest(http.MethodPost, testMailPath, bytes.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+bearer(t, uuid.NewString(), service, "skynotify:access", "skynotify:mails:send"))
		request.Header.Set("Content-Type", "application/json")
		response, err := app.Test(request, fiber.TestConfig{Timeout: 30 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		var failure testMailFailure
		_ = json.NewDecoder(response.Body).Decode(&failure)
		response.Body.Close()
		if service && (response.StatusCode != fiber.StatusForbidden || failure.Code != "mail_test.people_only") {
			t.Errorf("a service: %d %s, want 403 mail_test.people_only", response.StatusCode, failure.Code)
		}
		if !service && response.StatusCode != fiber.StatusCreated {
			t.Errorf("a person: %d %s", response.StatusCode, failure.Code)
		}
	}
}

// Nothing that lists, counts or reports the sends changes when a test mail is
// queued, and when it is sent: the send list in every order, its file, its
// report, its summary, the address's history, the bounce rate, and the test
// mail's own page and row.
func TestATestMailIsInNoListOrCount(t *testing.T) {
	w := newFormSourceWorld(t, purposesOn())
	auth := middlewares.NewAuthMiddleware("skynotify", "http://keycloak.invalid", middlewares.AudienceOff)
	reads := fiber.New(fiber.Config{ErrorHandler: errorHandler})
	api := reads.Group("/v1")
	api.Use(func(c fiber.Ctx) error {
		c.Locals("user_id", baska.sub)
		c.Locals("roles", baska.roles)
		return c.Next()
	})
	registerMailTaskRoutes(api, auth, handlers.NewMailHandler(w.store, w.mail, w.directory))
	registerSuppressionRoutes(api, auth, handlers.NewSuppressionHandler(w.store))
	get := func(path string) (int, string) {
		t.Helper()
		response, err := reads.Test(httptest.NewRequest(http.MethodGet, path, nil), fiber.TestConfig{Timeout: 30 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, response.Header.Get("X-Total-Count") + "\n" + string(raw)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := w.store.Conn.Exec(context.Background(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const sent = `UPDATE mail_queue SET status = 'sent', sent_at = now() WHERE status = 'pending'`

	if status, raw := w.call("yusuf", http.MethodPost, "/v1/mail_tasks", w.listSend(), nil); status != fiber.StatusCreated {
		t.Fatalf("a send: %d %s", status, raw)
	}
	exec(sent)
	paths := []string{
		"/v1/mail_tasks", "/v1/mail_tasks?_sort=open_rate", "/v1/mail_tasks?_order=asc", "/v1/mail_tasks?kind=single",
		"/v1/mail_tasks?q=deneme", "/v1/mail_tasks/report", "/v1/mail_tasks.csv",
		"/v1/recipients/history?email=" + url.QueryEscape("deneme@example.com"),
		"/v1/recipients/history?email=" + url.QueryEscape("ayse@example.com"),
	}
	settled := append([]string{"/v1/mail_tasks/summary", "/v1/suppressions/bounces"}, paths...)
	before := map[string]string{}
	for _, path := range settled {
		status, raw := get(path)
		if status != fiber.StatusOK {
			t.Fatalf("%s: %d %s", path, status, raw)
		}
		before[path] = raw
	}
	unchanged := func(when string, paths []string) {
		t.Helper()
		for _, path := range paths {
			if _, raw := get(path); raw != before[path] {
				t.Errorf("%s %s changed:\n%s\nwas\n%s", when, path, raw, before[path])
			}
		}
	}

	if status, raw := w.call("yusuf", http.MethodPost, testMailPath, w.testSend("deneme@example.com", "ayse@example.com"), nil); status != fiber.StatusCreated {
		t.Fatalf("a test: %d %s", status, raw)
	}
	unchanged("queued:", paths)
	var task, row uuid.UUID
	if err := w.store.Conn.QueryRow(context.Background(), `SELECT task_id, id FROM mail_queue WHERE recipient_email = 'deneme@example.com'`).Scan(&task, &row); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/mail_tasks/" + task.String(), "/v1/mail_queue/" + row.String()} {
		if status, raw := get(path); status != fiber.StatusNotFound {
			t.Errorf("%s: %d %s, want 404", path, status, raw)
		}
	}
	exec(sent)
	unchanged("sent:", settled)
}

// A test of a mail with fields left out goes, and says which: what a scheduled
// send of it would be refused for.
func TestATestMailNamesWhatItLacks(t *testing.T) {
	w := newFormSourceWorld(t, purposesOn())
	letter := w.seedTemplate("club.letter", "Mektup", "{{.Konu}}", "<p>{{.Metin}}</p>{{if .Not}}<p>{{.Not}}</p>{{end}}", "x", `[{"name": "Metin", "reason": null}]`)
	for name, c := range map[string]struct {
		variables map[string]any
		missing   string
	}{
		"nothing":                 {map[string]any{"Konu": "Duyuru", "Metin": "Merhaba", "Not": ""}, `[]`},
		"two, and a null":         {map[string]any{"Not": nil}, `["Konu","Metin","Not"]`},
		"a Required one is empty": {map[string]any{"Konu": "", "Metin": " ", "Not": ""}, `["Metin"]`},
		"everything":              {nil, `["Konu","Metin","Not"]`},
	} {
		var sent struct {
			Queued  int             `json:"queued"`
			Missing json.RawMessage `json:"missing"`
		}
		status, raw := w.call("yusuf", http.MethodPost, testMailPath,
			with(w.testSend("deneme@example.com"), map[string]any{"template_id": letter.ID, "body_variables": c.variables}), &sent)
		if status != fiber.StatusCreated || sent.Queued != 1 || string(sent.Missing) != c.missing {
			t.Errorf("%s: %d %s, want it queued and missing %s", name, status, raw, c.missing)
		}
	}
}

// Who sent a test mail: GET /v1/mail_test_sends, newest first, for the audit
// role alone. The roles that send tests and read the sends do not read it.
func TestTestMailsAreListedForTheAuditRole(t *testing.T) {
	w := newFormSourceWorld(t, purposesOn())
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := w.store.Conn.Exec(context.Background(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO mail_suppressions (address, source, reason_code) VALUES ('engelli@example.com', 'dsn', '5.1.10')`)
	for _, recipients := range [][]string{{"deneme@example.com", "engelli@example.com"}, {"engelli@example.com"}} {
		if status, raw := w.call("yusuf", http.MethodPost, testMailPath, w.testSend(recipients...), nil); status != fiber.StatusCreated {
			t.Fatalf("a test: %d %s", status, raw)
		}
	}
	exec(`INSERT INTO mail_test_sends (kind, template_id, recipients, queued, task_id, actor_sub, actor_name) VALUES ('news', $1, 1, 1, $2, $3, NULL)`,
		uuid.New(), uuid.New(), elif.sub)
	exec(`UPDATE mail_test_sends SET created_at = '2026-12-01 10:00+03'::timestamptz + id * interval '1 day'`)

	list := func(query string) ([]handlers.TestMailRecord, string) {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "/v1/mail_test_sends"+query, nil)
		request.Header.Set("X-Test-User", "dk")
		response, err := w.app.Test(request, fiber.TestConfig{Timeout: 30 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != fiber.StatusOK || response.Header.Get("Cache-Control") != "no-store" || strings.Contains(string(raw), "@") {
			t.Fatalf("%s: %d, Cache-Control %q, %s", query, response.StatusCode, response.Header.Get("Cache-Control"), raw)
		}
		var records []handlers.TestMailRecord
		if err := json.Unmarshal(raw, &records); err != nil {
			t.Fatal(err)
		}
		return records, response.Header.Get("X-Total-Count")
	}
	records, total := list("")
	if len(records) != 3 || total != "3" {
		t.Fatalf("%d records of %s, want the three", len(records), total)
	}
	if news := records[0]; news.Kind != "news" || str(news.Actor.Sub) != elif.sub || news.Actor.Name != nil || news.TemplateName != nil || news.TemplateVersionSeq != nil {
		t.Errorf("a News record's test: %+v", news)
	}
	if none := records[1]; none.Recipients != 1 || none.Queued != 0 {
		t.Errorf("a test that went to nobody: %+v", none)
	}
	if last := records[2]; last.Kind != "send" || str(last.Actor.Sub) != yusuf.sub || str(last.Actor.Name) != yusuf.name || last.TemplateID != w.freeBasic.ID ||
		str(last.TemplateKey) != "free.basic" || str(last.TemplateName) != "Serbest Gönderim" || last.TemplateVersionSeq == nil || *last.TemplateVersionSeq != 1 ||
		last.TemplateVersionID == nil || last.Recipients != 2 || last.Queued != 1 {
		t.Errorf("the first test: %+v", last)
	}
	for query, want := range map[string][2]string{
		"?_start=1&_end=2":                       {"send", "3"},
		"?kind=news":                             {"news", "1"},
		"?kind=send&from=2026-12-03":             {"send", "1"},
		"?from=2026-12-02&to=2026-12-02":         {"send", "1"},
		"?to=2026-12-02T09:59:59%2B03:00":        {"", "0"},
		"?kind=news&to=2026-12-03T10:00:00.000Z": {"", "0"},
	} {
		records, total := list(query)
		kinds := make([]string, len(records))
		for i, record := range records {
			kinds[i] = record.Kind
		}
		if got := strings.Join(kinds, " "); got != want[0] || total != want[1] {
			t.Errorf("%s: %q of %s, want %q of %s", query, got, total, want[0], want[1])
		}
	}
	for _, query := range []string{"?kind=hepsi", "?from=dun", "?to=yarin", "?from=2026-12-04&to=2026-12-03"} {
		if status, raw := w.call("dk", http.MethodGet, "/v1/mail_test_sends"+query, nil, nil); status != fiber.StatusBadRequest {
			t.Errorf("%s: %d %s, want 400", query, status, raw)
		}
	}
	for _, who := range []string{"baska", "yusuf", "source-single-sender", "elif"} {
		if status, raw := w.call(who, http.MethodGet, "/v1/mail_test_sends", nil, nil); status != fiber.StatusForbidden {
			t.Errorf("%s: %d %s, want 403", who, status, raw)
		}
	}

	erasure := database.AccountErasure{RequestID: uuid.New(), Subject: yusuf.sub, Emails: []string{yusuf.email}}
	if _, err := w.store.EraseAccount(context.Background(), erasure); err != nil {
		t.Fatal(err)
	}
	if records, _ := list("?kind=send"); str(records[0].Actor.Sub) == yusuf.sub || str(records[0].Actor.Name) != database.DeletedUserName {
		t.Errorf("an erased account: %+v", records[0].Actor)
	}
}
