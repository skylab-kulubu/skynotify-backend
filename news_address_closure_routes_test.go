package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/internal/news"
	"github.com/skylab-kulubu/skynotify-backend/internal/unsubscribe"
	"github.com/skylab-kulubu/skynotify-backend/pkg/validator"
)

// POST /v1/news_sends/address-closure through the chain production registers:
// since when News mail is closed to a person's own addresses. It says what
// the next send does (docs/gonderim-kaynaklari.md, "Kapalı adres").
func TestNewsAddressClosure(t *testing.T) {
	logs := captureLogs(t)
	w := newNewsWorld(t, true)
	w.seedTemplate()
	ctx := context.Background()
	app := fiber.New(fiber.Config{ErrorHandler: errorHandler, StructValidator: validator.NewStructValidator()})
	auth := middlewares.NewAuthMiddleware("skynotify", newsUserinfo(t), middlewares.AudienceOff)
	registerNewsAddressClosureRoute(protectedAPI(app, auth, nil), auth, handlers.NewNewsAddressClosureHandler(w.store))
	ask := func(token, body string) (int, string) {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/v1/news_sends/address-closure", strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		response, err := app.Test(request, fiber.TestConfig{Timeout: 30 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(response.Body)
		if response.StatusCode == fiber.StatusOK && response.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("Cache-Control %q", response.Header.Get("Cache-Control"))
		}
		return response.StatusCode, string(raw)
	}
	core := bearer(t, newsService, true, newsServiceRoles...)
	closedAt := func(email string, others ...string) *time.Time {
		t.Helper()
		body, err := json.Marshal(map[string]any{"email": email, "other_emails": others})
		if err != nil {
			t.Fatal(err)
		}
		status, raw := ask(core, string(body))
		var answer struct {
			ClosedAt *time.Time `json:"closed_at"`
		}
		if status != fiber.StatusOK || json.Unmarshal([]byte(raw), &answer) != nil || !strings.Contains(raw, `"closed_at"`) {
			t.Fatalf("%d %s", status, raw)
		}
		return answer.ClosedAt
	}

	// Elif got a News mail before she had an account; Deniz never did.
	w.withPaid("members", paid("elif@example.net"))
	if sent := w.post(bearer(t, yk, false, announcerRoles...), newsSend("kayitlar", "members")); sent.status != fiber.StatusCreated {
		t.Fatalf("send: %d %s", sent.status, sent.raw)
	}
	if at := closedAt("elif@example.net"); at != nil {
		t.Fatalf("an open address: closed at %s", at)
	}
	for _, address := range []string{"elif@example.net", "deniz@example.net"} {
		if err := w.store.Unsubscribe(ctx, address, unsubscribe.StreamDuyuru); err != nil {
			t.Fatal(err)
		}
	}
	record := func(address string) time.Time {
		t.Helper()
		var at time.Time
		if err := w.store.Conn.QueryRow(ctx, `SELECT created_at FROM mail_unsubscribes WHERE address = $1`, address).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	elif, deniz := record("elif@example.net"), record("deniz@example.net")
	if at := closedAt(" Elif@Example.net "); at == nil || !at.Equal(elif) {
		t.Errorf("the account's address: closed at %v, want %s", at, elif)
	}
	// Any other verified address of theirs counts alike, whatever mail it was
	// closed from: Elif's a News mail, Deniz's none.
	if at := closedAt("yeni@example.net", "elif@example.net"); at == nil || !at.Equal(elif) {
		t.Errorf("the address before the account: closed at %v, want %s", at, elif)
	}
	if at := closedAt("yeni@example.net", "deniz@example.net"); at == nil || !at.Equal(deniz) {
		t.Errorf("another address no News mail went to: closed at %v, want %s", at, deniz)
	}
	if at := closedAt("deniz@example.net", "elif@example.net"); at == nil || !at.Equal(deniz) {
		t.Errorf("two closed ones: closed at %v, want the later, %s", at, deniz)
	}
	// Leaving again renews it; coming back on the link's page ends it.
	if err := w.store.Unsubscribe(ctx, "elif@example.net", unsubscribe.StreamDuyuru); err != nil {
		t.Fatal(err)
	}
	if at := closedAt("elif@example.net"); at == nil || !at.After(elif) {
		t.Errorf("left again: closed at %v, want after %s", at, elif)
	}
	if _, err := w.store.Resubscribe(ctx, "elif@example.net", unsubscribe.StreamDuyuru); err != nil {
		t.Fatal(err)
	}
	if at := closedAt("elif@example.net"); at != nil {
		t.Errorf("back: closed at %s", at)
	}
	// A bounced address is not the person's choice.
	if _, err := w.store.Conn.Exec(ctx, `INSERT INTO mail_suppressions (address, source, reason_code) VALUES ('donen@example.net', 'smtp', '5.1.1')`); err != nil {
		t.Fatal(err)
	}
	if at := closedAt("donen@example.net"); at != nil {
		t.Errorf("a bounced address: closed at %s", at)
	}

	// The answer and the send agree: closed until the person turns it on.
	if err := w.store.Unsubscribe(ctx, "zeynep@example.org", unsubscribe.StreamDuyuru); err != nil {
		t.Fatal(err)
	}
	closed := closedAt("zeynep@example.org")
	if closed == nil {
		t.Fatal("zeynep is not closed")
	}
	w.newRecord("ikinci")
	w.audience("members", func([]news.Person) []news.Person {
		zeynep := member("1a000000-0000-4000-8000-000000000003", "zeynep@example.org", "SKY LAB hesabın olduğu için", "club:duyuru")
		zeynep.TurnedOnAt = closed.Add(time.Second)
		return []news.Person{zeynep}
	})
	if sent := w.post(bearer(t, yk, false, announcerRoles...), newsSend("ikinci", "members")); sent.status != fiber.StatusCreated || sent.result.Queued != 1 {
		t.Errorf("turned on after closed_at: %d %s", sent.status, sent.raw)
	}

	// So do they about another address of theirs, one a News mail went to before
	// they opened the account: the person's mail goes to another one meanwhile.
	if err := w.store.Unsubscribe(ctx, "elif@example.net", unsubscribe.StreamDuyuru); err != nil {
		t.Fatal(err)
	}
	const elifSub = "1a000000-0000-4000-8000-000000000061"
	w.opened("elif@example.net", elifSub)
	other := closedAt("yeni@example.net", "elif@example.net")
	if other == nil {
		t.Fatal("elif's other address is not closed")
	}
	for slug, step := range map[string]struct {
		turnedOn time.Time
		goes     int
	}{"once-acmis": {other.Add(-time.Second), 0}, "sonra-acmis": {other.Add(time.Second), 1}} {
		w.newRecord(slug)
		w.audience("members", func([]news.Person) []news.Person {
			elif := member(elifSub, "yeni@example.net", "SKY LAB hesabın olduğu için", "club:duyuru")
			elif.TurnedOnAt = step.turnedOn
			return []news.Person{elif, member("1a000000-0000-4000-8000-000000000002", "mehmet@example.org", "SKY LAB hesabın olduğu için", "club:duyuru")}
		})
		sent := w.post(bearer(t, yk, false, announcerRoles...), newsSend(slug, "members"))
		if sent.status != fiber.StatusCreated {
			t.Fatalf("%s: %d %s", slug, sent.status, sent.raw)
		}
		if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1 AND recipient_sub = $2 AND status = 'pending'`, sent.result.ID, elifSub); n != step.goes {
			t.Errorf("%s: %d mails, want %d", slug, n, step.goes)
		}
	}

	// Core's service account alone: whether an address is closed is told to
	// nobody else, whatever roles they hold.
	for name, token := range map[string]string{
		"a person with every role":   bearer(t, yk, false, append([]string{handlers.MailsReadRole}, newsServiceRoles...)...),
		"core without the role":      bearer(t, newsService, true, "skynotify:access"),
		"another service":            realmToken(t, map[string]any{"sub": newsService, "azp": "forms", "client_id": "forms", "test_roles": newsServiceRoles}),
		"a person who reads records": bearer(t, yk, false, "skynotify:access", handlers.MailsReadRole),
	} {
		if status, raw := ask(token, `{"email":"zeynep@example.org"}`); status != fiber.StatusForbidden || strings.Contains(raw, "closed_at") {
			t.Errorf("%s: %d %s", name, status, raw)
		}
	}
	for _, body := range []string{`{}`, `{"email":""}`, `{"email":"a@example.net","other_emails":[""]}`,
		`{"email":"a@example.net","other_emails":["1@x.y","2@x.y","3@x.y","4@x.y","5@x.y","6@x.y"]}`} {
		if status, raw := ask(core, body); status != fiber.StatusBadRequest {
			t.Errorf("%s: %d %s", body, status, raw)
		}
	}
	for _, address := range []string{"elif@example.net", "deniz@example.net", "yeni@example.net", "donen@example.net"} {
		if strings.Contains(logs.String(), address) {
			t.Errorf("the log names %s", address)
		}
	}
}
