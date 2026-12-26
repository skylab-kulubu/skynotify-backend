package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Nerzal/gocloak/v13"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/keycloak"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/internal/migrations"
	"github.com/skylab-kulubu/skynotify-backend/internal/push"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
	"github.com/skylab-kulubu/skynotify-backend/internal/tracking"
	"github.com/skylab-kulubu/skynotify-backend/pkg/validator"
)

// POST /v1/notifications through the chain production registers: the token
// check (against testRealm's keys), skynotify:access, the role,
// the service account check, the handler, the real database and queue. No
// dispatcher is started.

const (
	coreService = "0c0c0c0c-0000-4000-8000-000000000001"
	formsBot    = "0c0c0c0c-0000-4000-8000-000000000002"
)

var (
	personAyse    = uuid.MustParse("1a000000-0000-4000-8000-000000000001")
	personMehmet  = uuid.MustParse("1a000000-0000-4000-8000-000000000002")
	personZeynep  = uuid.MustParse("1a000000-0000-4000-8000-000000000003")
	personGone    = uuid.MustParse("1a000000-0000-4000-8000-000000000004")
	personOff     = uuid.MustParse("1a000000-0000-4000-8000-000000000005")
	personNoMail  = uuid.MustParse("1a000000-0000-4000-8000-000000000006")
	personPending = uuid.MustParse("1a000000-0000-4000-8000-000000000007")
	personBroken  = uuid.MustParse("1a000000-0000-4000-8000-000000000008")
)

// people is Keycloak's users as GetUser reads them; asked counts the lookups,
// down answers none, and keycloak, when set, is asked instead of users.
type people struct {
	mu    sync.Mutex
	users map[string]*gocloak.User
	asked int
	down  bool

	keycloak keycloak.Client
}

func (p *people) GetUser(ctx context.Context, id string) (*gocloak.User, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked++
	if p.keycloak != nil {
		return p.keycloak.GetUser(ctx, id)
	}
	if p.down || id == personBroken.String() {
		return nil, errors.New("keycloak did not answer")
	}
	return p.users[id], nil
}

func keycloakUser(email string, enabled, verified bool, first, last string) *gocloak.User {
	return &gocloak.User{Email: gocloak.StringP(email), Enabled: gocloak.BoolP(enabled), EmailVerified: gocloak.BoolP(verified),
		FirstName: gocloak.StringP(first), LastName: gocloak.StringP(last)}
}

type notificationWorld struct {
	t      *testing.T
	store  *database.Store
	app    *fiber.App
	people *people
}

// claimsUserinfo is the realm /v1 verifies this package's tokens against
// (testRealm); realmToken writes their test_roles as Keycloak writes roles.
func claimsUserinfo(t *testing.T) string {
	t.Helper()
	return testRealm.URL
}

func newNotificationWorld(t *testing.T, opts ...mailer.Option) *notificationWorld {
	t.Helper()
	return newNotificationWorldWithPush(t, push.Off, opts...)
}

func newNotificationWorldWithPush(t *testing.T, pushMode push.Mode, opts ...mailer.Option) *notificationWorld {
	t.Helper()
	ctx := context.Background()
	postgres := testpostgres.StartDatabase(t)
	if _, err := migrations.Run(ctx, postgres.URL, 0); err != nil {
		t.Fatal(err)
	}
	store := database.NewStore(postgres.Pool)
	for _, statement := range []string{
		`INSERT INTO templates (key, name, subject, html_content, plain_text_content, react_email_content, content_sensitive)
		 VALUES ('event.cancelled', 'Etkinlik iptal', '{{.EventName}} iptal', '<p>Merhaba {{.FullName}}, {{.EventName}} iptal.</p>', 'Merhaba {{.FullName}}', '', false),
		        ('core.certificate', 'Sertifika', 'Sertifikan', '<p>{{.FullName}}</p>', '{{.FullName}}', '', false)`,
		`INSERT INTO notification_types (key, category, required, default_channels, lane)
		 VALUES ('event.cancelled', 'events', false, '{email}', 'bulk'),
		        ('core.certificate', NULL, true, '{email}', 'system'),
		        ('event.orphan', 'events', false, '{email}', 'bulk')`,
		`INSERT INTO notification_types (key, required, archived_at) VALUES ('event.old', true, now())`,
	} {
		if _, err := postgres.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	directory := &people{users: map[string]*gocloak.User{
		personAyse.String():    keycloakUser("ayse@example.com", true, true, "Ayşe", "Kaya"),
		personMehmet.String():  keycloakUser("mehmet@example.com", true, true, "Mehmet", "Demir"),
		personOff.String():     keycloakUser("off@example.com", false, true, "Kapalı", "Hesap"),
		personNoMail.String():  keycloakUser("", true, false, "Adres", "Yok"),
		personPending.String(): keycloakUser("pending@example.com", true, false, "Doğrulanmamış", "Adres"),
	}}

	app := notificationApp(t, store, directory, pushMode, opts...)
	return &notificationWorld{t: t, store: store, app: app, people: directory}
}

func notificationApp(t *testing.T, store *database.Store, directory handlers.PersonDirectory, pushMode push.Mode, opts ...mailer.Option) *fiber.App {
	t.Helper()
	app := fiber.New(fiber.Config{ErrorHandler: errorHandler, StructValidator: validator.NewStructValidator()})
	auth := middlewares.NewAuthMiddleware("skynotify", claimsUserinfo(t), middlewares.AudienceOff)
	// As main registers them: the person's own routes before /v1's chain.
	registerInboxRoutes(app, auth, nil, handlers.NewInboxHandler(store))
	api := protectedAPI(app, auth, nil)
	registerNotificationRoutes(api, auth, handlers.NewNotificationHandler(store, mailer.NewMailer(store, mailer.SMTPConfig{}, mailer.SenderOn, opts...), directory, handlers.WithPush(pushMode), handlers.WithAddressLink(addressLink)))
	return app
}

// bearer is a token as Keycloak would issue it: a service account's carries
// client_id = azp, a person's none.
func bearer(t *testing.T, sub string, service bool, roles ...string) string {
	t.Helper()
	claims := map[string]any{"sub": sub, "azp": "account-center", "test_roles": roles}
	if service {
		claims["azp"], claims["client_id"] = "core", "core"
	}
	return realmToken(t, claims)
}

var coreRoles = []string{"skynotify:access", handlers.NotificationsSendRole}

type sent struct {
	status   int
	replayed string
	raw      []byte
	result   handlers.NotificationResult
	error    struct {
		Code   string         `json:"code"`
		Params map[string]any `json:"params"`
	}
}

func (w *notificationWorld) post(token, key string, body any) sent {
	w.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		w.t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/v1/notifications", bytes.NewReader(raw))
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	response, err := w.app.Test(request, fiber.TestConfig{Timeout: 30 * time.Second})
	if err != nil {
		w.t.Fatal(err)
	}
	var s sent
	s.status, s.replayed = response.StatusCode, response.Header.Get("Idempotent-Replayed")
	s.raw, _ = io.ReadAll(response.Body)
	if s.status == fiber.StatusCreated {
		if err := json.Unmarshal(s.raw, &s.result); err != nil {
			w.t.Fatalf("decode %s: %v", s.raw, err)
		}
	} else {
		_ = json.Unmarshal(s.raw, &s.error)
	}
	return s
}

func (w *notificationWorld) count(query string, args ...any) int {
	w.t.Helper()
	var n int
	if err := w.store.Conn.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

type queued struct {
	email, name string
	sub         *uuid.UUID
	priority    int16
}

func (w *notificationWorld) rows(task uuid.UUID) map[string]queued {
	w.t.Helper()
	rows, err := w.store.Conn.Query(context.Background(),
		`SELECT recipient_email, recipient_full_name, recipient_sub, priority FROM mail_queue WHERE task_id = $1`, task)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]queued{}
	for rows.Next() {
		var q queued
		if err := rows.Scan(&q.email, &q.name, &q.sub, &q.priority); err != nil {
			w.t.Fatal(err)
		}
		out[q.email] = q
	}
	return out
}

func recipient(sub uuid.UUID, email string, allowed ...string) map[string]any {
	r := map[string]any{"sub": sub}
	if email != "" {
		r["email"] = email
	}
	if allowed != nil {
		r["allowed_channels"] = allowed
	}
	return r
}

func notification(kind string, recipients ...map[string]any) map[string]any {
	return map[string]any{
		"type":       kind,
		"recipients": recipients,
		"variables":  map[string]any{"EventName": "Kodlama Gecesi"},
		"source":     map[string]any{"kind": "event", "ref": "evt-1"},
	}
}

// A required type goes on its channels whatever the person allows, in its
// lane, to the person by sub.
func TestARequiredTypeIgnoresAllowedChannels(t *testing.T) {
	w := newNotificationWorld(t)
	s := w.post(bearer(t, coreService, true, coreRoles...), "cert-1", notification("core.certificate",
		recipient(personAyse, "", []string{}...), recipient(personMehmet, "", "push")))
	if s.status != fiber.StatusCreated {
		t.Fatalf("status %d %s", s.status, s.raw)
	}
	email := s.result.Channels["email"]
	if email.Queued != 2 || len(email.Skipped) != 0 || email.TaskID == nil || s.result.Recipients != 2 {
		t.Fatalf("result %s", s.raw)
	}
	rows := w.rows(*email.TaskID)
	ayse := rows["ayse@example.com"]
	if len(rows) != 2 || ayse.name != "Ayşe Kaya" || ayse.sub == nil || *ayse.sub != personAyse || ayse.priority != int16(mailer.PrioritySystem) {
		t.Fatalf("rows %+v", rows)
	}
	if n := w.count(`SELECT count(*) FROM mail_tasks WHERE notification_id = $1 AND id = $2`, s.result.ID, *email.TaskID); n != 1 {
		t.Errorf("the send is not the notification's: %d", n)
	}
}

// An optional type goes only where core allows the person: an empty
// allowed_channels opens no channel, and every recipient must carry the field.
func TestAnOptionalTypeGoesOnlyWhereThePersonAllows(t *testing.T) {
	w := newNotificationWorld(t)
	token := bearer(t, coreService, true, coreRoles...)
	s := w.post(token, "cancel-1", notification("event.cancelled",
		recipient(personAyse, "ayse.kisisel@example.com", []string{}...),
		recipient(personMehmet, "", "email"),
		recipient(personZeynep, "zeynep@example.com", "push", "inbox")))
	if s.status != fiber.StatusCreated {
		t.Fatalf("status %d %s", s.status, s.raw)
	}
	email := s.result.Channels["email"]
	if email.Queued != 1 || email.Skipped["not_allowed"] != 2 || email.TaskID == nil {
		t.Fatalf("result %s", s.raw)
	}
	rows := w.rows(*email.TaskID)
	if _, ok := rows["mehmet@example.com"]; !ok || len(rows) != 1 || rows["mehmet@example.com"].priority != int16(mailer.PriorityBulk) {
		t.Fatalf("rows %+v", rows)
	}

	s = w.post(token, "cancel-2", notification("event.cancelled", recipient(personAyse, "ayse@example.com", "email"), recipient(personMehmet, "")))
	if s.status != fiber.StatusBadRequest || s.error.Code != "notification.allowed_channels_required" || s.error.Params["recipient"] != float64(1) {
		t.Fatalf("missing allowed_channels: %d %s", s.status, s.raw)
	}

	// Nobody allowed: the notification is kept with its answer, no send.
	s = w.post(token, "cancel-3", notification("event.cancelled", recipient(personAyse, "ayse@example.com", []string{}...)))
	if s.status != fiber.StatusCreated || s.result.Channels["email"].TaskID != nil || s.result.Channels["email"].Skipped["not_allowed"] != 1 {
		t.Fatalf("nobody allowed: %d %s", s.status, s.raw)
	}
}

// Without an address in the request the person's primary e-mail is read from
// Keycloak: an unknown person, a disabled account, no address and an
// unverified one are skipped, each for its reason.
func TestRecipientsWithoutAnAddressAreSkippedForTheirReason(t *testing.T) {
	w := newNotificationWorld(t)
	s := w.post(bearer(t, coreService, true, coreRoles...), "cert-2", notification("core.certificate",
		recipient(personAyse, ""), recipient(personGone, ""), recipient(personOff, ""),
		recipient(personNoMail, ""), recipient(personPending, ""), recipient(personMehmet, "mehmet.okul@example.com"),
		recipient(personAyse, "")))
	if s.status != fiber.StatusCreated {
		t.Fatalf("status %d %s", s.status, s.raw)
	}
	email := s.result.Channels["email"]
	want := map[string]int{"unknown_person": 1, "disabled": 1, "no_address": 1, "unverified": 1}
	if email.Queued != 2 || len(email.Skipped) != len(want) || s.result.Duplicates != 1 || s.result.Recipients != 6 {
		t.Fatalf("result %s", s.raw)
	}
	for reason, n := range want {
		if email.Skipped[reason] != n {
			t.Errorf("skipped %s = %d, want %d", reason, email.Skipped[reason], n)
		}
	}
	rows := w.rows(*email.TaskID)
	if _, ok := rows["ayse@example.com"]; !ok {
		t.Errorf("Keycloak's address was not used: %+v", rows)
	}
	if _, ok := rows["mehmet.okul@example.com"]; !ok {
		t.Errorf("the request's address was not used: %+v", rows)
	}
	if w.people.asked != 5 {
		t.Errorf("Keycloak asked %d times, want 5 (once per person without an address)", w.people.asked)
	}

	// Keycloak not answering queues nothing and keeps nothing.
	before := w.count(`SELECT count(*) FROM notifications`)
	s = w.post(bearer(t, coreService, true, coreRoles...), "cert-3", notification("core.certificate", recipient(personAyse, ""), recipient(personBroken, "")))
	if s.status != fiber.StatusServiceUnavailable || s.error.Code != "notification.directory_unavailable" {
		t.Fatalf("Keycloak down: %d %s", s.status, s.raw)
	}
	if after := w.count(`SELECT count(*) FROM notifications`); after != before {
		t.Errorf("a notification was kept although Keycloak did not answer")
	}
}

// A channel this image does not know (a newer one's SMS, after a rollback)
// is never e-mail: the type's other channels go as they would without it, and
// a warning names what was left out. A type with no channel it knows is
// refused and keeps nothing, so the caller's retry still delivers.
func TestAChannelNotKnownIsNeverEmail(t *testing.T) {
	w := newInboxWorld(t)
	if _, err := w.store.Conn.Exec(context.Background(), `
		ALTER TABLE notification_types DROP CONSTRAINT notification_types_channels;
		UPDATE notification_types SET default_channels = '{sms,email,inbox}' WHERE key = 'event.reminder';
		UPDATE notification_types SET default_channels = '{email,sms}' WHERE key = 'core.certificate';
		UPDATE notification_types SET default_channels = '{sms}' WHERE key = 'team.joined'`); err != nil {
		t.Fatal(err)
	}
	sink := &lockedBuffer{}
	previous := log.Logger
	log.Logger = zerolog.New(sink)
	t.Cleanup(func() { log.Logger = previous })
	warnings := func() (lines []map[string]any) {
		for _, line := range strings.Split(sink.String(), "\n") {
			var entry map[string]any
			if json.Unmarshal([]byte(line), &entry) == nil && entry["event"] == "notification_channel_unknown" {
				lines = append(lines, entry)
			}
		}
		return lines
	}

	// Optional, everyone allowing sms too: one e-mail and one item each.
	result := w.send("reminder-sms", reminder("evt-1",
		recipient(personAyse, "ayse@example.com", "email", "sms"), recipient(personMehmet, "mehmet@example.com", "sms")))
	if len(result.Channels) != 2 || result.Channels["email"].Queued != 1 || result.Channels["email"].Skipped["not_allowed"] != 1 || result.Channels["inbox"].Queued != 2 {
		t.Fatalf("optional type: %+v", result)
	}
	// Required: allowed_channels is not looked at, still one e-mail.
	required := w.send("cert-sms", notification("core.certificate", recipient(personAyse, "ayse@example.com")))
	if len(required.Channels) != 1 || required.Channels["email"].Queued != 1 {
		t.Fatalf("required type: %+v", required)
	}
	if n := w.count(`SELECT count(*) FROM mail_queue`); n != 2 {
		t.Errorf("%d e-mails queued, want 2", n)
	}
	lines := warnings()
	if len(lines) != 2 || lines[0]["level"] != "warn" || lines[0]["channel"] != "sms" || lines[0]["type"] != "event.reminder" ||
		lines[0]["notification_id"] != result.ID.String() || lines[0]["recipients"] != float64(2) || lines[1]["notification_id"] != required.ID.String() {
		t.Errorf("warnings %v", lines)
	}
	// A retry answers the first answer: nothing more is queued or warned about.
	w.send("cert-sms", notification("core.certificate", recipient(personAyse, "ayse@example.com")))
	if got := len(warnings()); got != 2 {
		t.Errorf("%d warnings after a retry, want 2", got)
	}

	before := w.count(`SELECT count(*) FROM notifications`)
	joined := map[string]any{"type": "team.joined", "recipients": []map[string]any{recipient(personZeynep, "zeynep@example.com")},
		"variables": map[string]any{"Team": "SKY SEC"}}
	s := w.post(bearer(t, coreService, true, coreRoles...), "joined-sms", joined)
	if s.status != fiber.StatusConflict || s.error.Code != "notification.channels_unknown" || s.error.Params["type"] != "team.joined" {
		t.Fatalf("only an unknown channel: %d %s", s.status, s.raw)
	}
	if after := w.count(`SELECT count(*) FROM notifications`); after != before {
		t.Errorf("a notification nobody could get was kept")
	}
	if n := w.count(`SELECT count(*) FROM mail_queue`); n != 2 {
		t.Errorf("%d e-mails queued after the refusal, want 2", n)
	}
	if lines = warnings(); len(lines) != 3 || lines[2]["channel"] != "sms" || lines[2]["type"] != "team.joined" {
		t.Errorf("warnings after the refusal %v", lines)
	}
	if text := sink.String(); strings.Contains(text, "ayse@example.com") || strings.Contains(text, personAyse.String()) {
		t.Errorf("the log names a person: %s", text)
	}

	// Once the type has a channel this image knows, the same key delivers.
	if _, err := w.store.Conn.Exec(context.Background(), `UPDATE notification_types SET default_channels = '{inbox,sms}' WHERE key = 'team.joined'`); err != nil {
		t.Fatal(err)
	}
	if retried := w.send("joined-sms", joined); retried.Channels["inbox"].Queued != 1 {
		t.Errorf("retry: %+v", retried)
	}
}

// The same Idempotency-Key from the same caller is one notification, one
// send and one row; with another request it is refused; another caller's key
// is its own.
func TestTheSameIdempotencyKeyQueuesOnce(t *testing.T) {
	w := newNotificationWorld(t)
	token := bearer(t, coreService, true, coreRoles...)
	body := notification("core.certificate", recipient(personAyse, "ayse@example.com"))
	first := w.post(token, "cert-once", body)
	second := w.post(token, "cert-once", body)
	if first.status != fiber.StatusCreated || second.status != fiber.StatusCreated || !reflect.DeepEqual(first.result, second.result) {
		t.Fatalf("first %d %s, second %d %s", first.status, first.raw, second.status, second.raw)
	}
	if first.replayed != "" || second.replayed != "true" {
		t.Errorf("Idempotent-Replayed first %q second %q", first.replayed, second.replayed)
	}
	if n := w.count(`SELECT count(*) FROM notifications`); n != 1 {
		t.Errorf("%d notifications, want 1", n)
	}
	if n := w.count(`SELECT count(*) FROM mail_tasks`); n != 1 {
		t.Errorf("%d sends, want 1", n)
	}
	if n := w.count(`SELECT count(*) FROM mail_queue`); n != 1 {
		t.Errorf("%d rows, want 1", n)
	}

	other := notification("core.certificate", recipient(personMehmet, "mehmet@example.com"))
	if s := w.post(token, "cert-once", other); s.status != fiber.StatusUnprocessableEntity || s.error.Code != "notification.idempotency_key_reused" {
		t.Fatalf("another request with the key: %d %s", s.status, s.raw)
	}
	if s := w.post(token, "", body); s.status != fiber.StatusBadRequest || s.error.Code != "notification.idempotency_key_required" {
		t.Fatalf("no key: %d %s", s.status, s.raw)
	}
	if s := w.post(bearer(t, formsBot, true, coreRoles...), "cert-once", body); s.status != fiber.StatusCreated || s.replayed != "" || s.result.ID == first.result.ID {
		t.Fatalf("another caller's key: %d %s", s.status, s.raw)
	}
	if n := w.count(`SELECT count(*) FROM mail_queue`); n != 2 {
		t.Errorf("%d rows after another caller, want 2", n)
	}
}

// Two requests with one key at the same time queue once: the second waits
// for the first and answers its answer.
func TestConcurrentRequestsWithOneKeyQueueOnce(t *testing.T) {
	w := newNotificationWorld(t)
	token := bearer(t, coreService, true, coreRoles...)
	body := notification("core.certificate", recipient(personAyse, "ayse@example.com"), recipient(personMehmet, "mehmet@example.com"))
	var wg sync.WaitGroup
	results := make([]sent, 4)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = w.post(token, "cert-race", body)
		}(i)
	}
	wg.Wait()
	for i, s := range results {
		if s.status != fiber.StatusCreated || s.result.ID != results[0].result.ID {
			t.Errorf("request %d: %d %s", i, s.status, s.raw)
		}
	}
	if n := w.count(`SELECT count(*) FROM mail_queue`); n != 2 {
		t.Errorf("%d rows, want 2", n)
	}
}

// Only a service account's token with skynotify:notifications:send may send.
func TestOnlyAServiceAccountWithTheRoleSendsNotifications(t *testing.T) {
	w := newNotificationWorld(t)
	body := notification("core.certificate", recipient(personAyse, "ayse@example.com"))
	if s := w.post(bearer(t, personAyse.String(), false, coreRoles...), "k1", body); s.status != fiber.StatusForbidden || s.error.Code != "auth.service_account_required" {
		t.Errorf("a person's token: %d %s", s.status, s.raw)
	}
	if s := w.post(bearer(t, coreService, true, "skynotify:access", "skynotify:mails:send"), "k2", body); s.status != fiber.StatusForbidden || s.error.Code != "server.forbidden" {
		t.Errorf("no role: %d %s", s.status, s.raw)
	}
	if n := w.count(`SELECT count(*) FROM notifications`); n != 0 {
		t.Errorf("%d notifications kept", n)
	}
}

// A type that is not there or archived is 422; one going by e-mail without a
// template of its key is 409.
func TestAnUnknownTypeOrOneWithoutItsEmailIsRefused(t *testing.T) {
	w := newNotificationWorld(t)
	token := bearer(t, coreService, true, coreRoles...)
	for kind, want := range map[string]struct {
		status int
		code   string
	}{
		"event.nothing": {fiber.StatusUnprocessableEntity, "notification.type_unknown"},
		"event.old":     {fiber.StatusUnprocessableEntity, "notification.type_unknown"},
		"event.orphan":  {fiber.StatusConflict, "notification.email_variant_missing"},
	} {
		s := w.post(token, "k-"+kind, notification(kind, recipient(personAyse, "ayse@example.com", "email")))
		if s.status != want.status || s.error.Code != want.code {
			t.Errorf("%s: %d %s, want %d %s", kind, s.status, s.raw, want.status, want.code)
		}
	}
}

// The Template seed states a type; it is read back as written.
func TestTheSeedStatesANotificationType(t *testing.T) {
	w := newNotificationWorld(t)
	seed := bearer(t, formsBot, false, "skynotify:access", "skynotify:templates:write", "skynotify:templates:read")
	call := func(method, path string, body any) (int, []byte) {
		var reader io.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			reader = bytes.NewReader(raw)
		}
		request := httptest.NewRequest(method, path, reader)
		request.Header.Set("Authorization", "Bearer "+seed)
		request.Header.Set("Content-Type", "application/json")
		response, err := w.app.Test(request)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(response.Body)
		return response.StatusCode, raw
	}
	status, raw := call(http.MethodPut, "/v1/notification_types/team.membership-added",
		map[string]any{"category": "teams", "required": false, "default_channels": []string{"email"}, "lane": "bulk"})
	var got handlers.NotificationType
	if status != fiber.StatusOK || json.Unmarshal(raw, &got) != nil || got.Key != "team.membership-added" ||
		got.Category == nil || *got.Category != "teams" || got.Required || got.Lane != "bulk" {
		t.Fatalf("PUT: %d %s", status, raw)
	}
	status, raw = call(http.MethodPut, "/v1/notification_types/team.membership-added",
		map[string]any{"category": nil, "required": true, "default_channels": []string{"email"}, "lane": "system"})
	if status != fiber.StatusOK || json.Unmarshal(raw, &got) != nil || got.Category != nil || !got.Required || got.Lane != "system" {
		t.Fatalf("PUT again: %d %s", status, raw)
	}
	if status, raw = call(http.MethodGet, "/v1/notification_types/team.membership-added", nil); status != fiber.StatusOK || !strings.Contains(string(raw), `"lane":"system"`) {
		t.Fatalf("GET: %d %s", status, raw)
	}
	for _, body := range []map[string]any{
		{"default_channels": []string{"push"}, "lane": "bulk"},
		{"default_channels": []string{"email"}, "lane": "fast"},
		{"category": "Kötü Kategori", "default_channels": []string{"email"}, "lane": "bulk"},
	} {
		if status, raw := call(http.MethodPut, "/v1/notification_types/team.membership-added", body); status != fiber.StatusBadRequest {
			t.Errorf("PUT %v: %d %s, want 400", body, status, raw)
		}
	}
}

// A recipient's unsubscribe_url is core's signed link: an
// optional type of the bulk lane keeps it on the person's row and renders it
// as .UnsubscribeUrl; a person without one gets neither. A required or
// system-lane type refuses it, and so does a link the header could not carry.
// A request without the field hashes as before it existed.
func TestAnUnsubscribeURLGoesOnlyWithAnOptionalBulkType(t *testing.T) {
	w := newNotificationWorld(t)
	ctx := context.Background()
	for _, statement := range []string{
		`INSERT INTO templates (key, name, subject, html_content, plain_text_content, react_email_content, content_sensitive)
		 VALUES ('club.digest', 'Duyuru', 'Duyuru', '<p>{{.FullName}}</p><a href="{{.UnsubscribeUrl}}">Abonelikten çık</a>', 'Çık: {{.UnsubscribeUrl}}', '', false),
		        ('event.reminder', 'Hatırlatma', 'Hatırlatma', '<p>{{.FullName}}</p>', '{{.FullName}}', '', false)`,
		`INSERT INTO notification_types (key, category, required, default_channels, lane)
		 VALUES ('club.digest', 'news', false, '{email}', 'bulk'),
		        ('event.reminder', 'events', false, '{email}', 'system')`,
	} {
		if _, err := w.store.Conn.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	token := bearer(t, coreService, true, coreRoles...)
	link := "https://api.yildizskylab.com/v1/communication-preferences/unsubscribe?t=AQEBGqzN0x8K-_c2Vj"
	withLink := func(r map[string]any, url string) map[string]any {
		r["unsubscribe_url"] = url
		return r
	}

	s := w.post(token, "digest-1", notification("club.digest",
		withLink(recipient(personAyse, "", "email"), link), recipient(personMehmet, "", "email")))
	if s.status != fiber.StatusCreated || s.result.Channels["email"].Queued != 2 {
		t.Fatalf("status %d %s", s.status, s.raw)
	}
	rows, err := w.store.Conn.Query(ctx, `SELECT recipient_email, list_unsubscribe_url, body, body_html FROM mail_queue WHERE task_id = $1`,
		*s.result.Channels["email"].TaskID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var email, body string
		var url, page *string
		if err := rows.Scan(&email, &url, &body, &page); err != nil {
			t.Fatal(err)
		}
		seen++
		switch email {
		case "ayse@example.com":
			if url == nil || *url != link || body != "Çık: "+link || page == nil || !strings.Contains(*page, `href="`+link+`"`) {
				t.Errorf("Ayşe's row: link %v, body %q, html %v", url, body, page)
			}
		case "mehmet@example.com":
			if url != nil || strings.Contains(body, "https://") {
				t.Errorf("Mehmet's row: link %v, body %q", url, body)
			}
		default:
			t.Errorf("a row for %s", email)
		}
	}
	if seen != 2 {
		t.Fatalf("%d rows", seen)
	}

	for name, tc := range map[string]struct {
		kind, url, code string
	}{
		"a required type":       {"core.certificate", link, "notification.unsubscribe_url_not_allowed"},
		"a system-lane type":    {"event.reminder", link, "notification.unsubscribe_url_not_allowed"},
		"http":                  {"club.digest", "http://api.yildizskylab.com/u?t=AQ", "notification.unsubscribe_url_invalid"},
		"a line break":          {"club.digest", "https://api.yildizskylab.com/u?t=AQ\r\nBcc: x@example.com", "notification.unsubscribe_url_invalid"},
		"an angle bracket":      {"club.digest", "https://api.yildizskylab.com/u?t=AQ>", "notification.unsubscribe_url_invalid"},
		"a user in the address": {"club.digest", "https://user@api.yildizskylab.com/u?t=AQ", "notification.unsubscribe_url_invalid"},
	} {
		t.Run(name, func(t *testing.T) {
			s := w.post(token, "digest-"+strings.ReplaceAll(name, " ", "-"), notification(tc.kind,
				recipient(personMehmet, "", "email"), withLink(recipient(personAyse, "", "email"), tc.url)))
			if s.status != fiber.StatusBadRequest || s.error.Code != tc.code || s.error.Params["recipient"] != float64(1) {
				t.Fatalf("%d %s, want 400 %s for recipient 1", s.status, s.raw, tc.code)
			}
		})
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE list_unsubscribe_url IS NOT NULL`); n != 1 {
		t.Errorf("rows with a link = %d, want Ayşe's alone", n)
	}

	// The field is left out of a request's JSON when empty, so a retry from
	// before it hashes the same.
	raw, err := json.Marshal(requests.NotificationRecipient{Sub: personAyse})
	if err != nil || strings.Contains(string(raw), "unsubscribe_url") {
		t.Errorf("an empty unsubscribe_url is written: %s %v", raw, err)
	}
}

// While every duyuru mail must carry its way out (SKYNOTIFY_BULK_PREFERENCE),
// an e-mail recipient of an optional bulk-lane type
// needs core's unsubscribe_url; one the e-mail does not go to does not, nor
// does a required type's.
func TestTheBulkPreferenceCheckNeedsANotificationsLink(t *testing.T) {
	w := newNotificationWorld(t, mailer.WithSendLanes(mailer.SendLanes{Purpose: true}), mailer.WithPreferenceGate(mailer.PreferenceGate{On: true}))
	if _, err := w.store.Conn.Exec(context.Background(), `
		INSERT INTO templates (key, name, subject, html_content, plain_text_content, react_email_content, content_sensitive)
		VALUES ('club.digest', 'Duyuru', 'Duyuru', '<p>{{.FullName}}</p>', '{{.FullName}}', '', false);
		INSERT INTO notification_types (key, category, required, default_channels, lane) VALUES ('club.digest', 'news', false, '{email}', 'bulk')`); err != nil {
		t.Fatal(err)
	}
	token := bearer(t, coreService, true, coreRoles...)
	link := "https://api.yildizskylab.com/v1/communication-preferences/unsubscribe?t=AQEBGqzN0x8K-_c2Vj"
	linked := recipient(personAyse, "", "email")
	linked["unsubscribe_url"] = link
	s := w.post(token, "digest-no-link", notification("club.digest", linked, recipient(personMehmet, "", "email")))
	if s.status != fiber.StatusBadRequest || s.error.Code != "notification.unsubscribe_url_required" || s.error.Params["recipient"] != float64(1) {
		t.Fatalf("%d %s, want 400 notification.unsubscribe_url_required for recipient 1", s.status, s.raw)
	}
	noEmail := recipient(personMehmet, "")
	noEmail["allowed_channels"] = []string{}
	s = w.post(token, "digest-no-email", notification("club.digest", linked, noEmail))
	if s.status != fiber.StatusCreated {
		t.Fatalf("a recipient the e-mail does not go to: %d %s", s.status, s.raw)
	}
	s = w.post(token, "certificate", notification("core.certificate", recipient(personMehmet, "", "email")))
	if s.status != fiber.StatusCreated {
		t.Fatalf("a required type: %d %s", s.status, s.raw)
	}
}

// seedRenewal makes the type a member without an account may get by address:
// optional, of the bulk lane, by e-mail alone.
func (w *notificationWorld) seedRenewal() {
	w.t.Helper()
	if _, err := w.store.Conn.Exec(context.Background(), `
		INSERT INTO templates (key, name, subject, html_content, plain_text_content, react_email_content, content_sensitive)
		VALUES ('club.membership-renewal', 'Yenileme', 'Yenileme', '<p>{{.FullName}}</p><a href="{{.UnsubscribeUrl}}">Kapat</a>', 'Kapat: {{.UnsubscribeUrl}}', '', false);
		INSERT INTO notification_types (key, category, required, default_channels, lane)
		VALUES ('club.membership-renewal', 'club', false, '{email}', 'bulk'), ('club.boxed', 'club', false, '{email,inbox,push}', 'bulk'), ('club.inbox-only', 'club', false, '{inbox}', 'bulk');
		INSERT INTO templates (key, name, subject, html_content, plain_text_content, react_email_content, content_sensitive)
		VALUES ('club.boxed', 'Kutulu', 'Kutulu', '', '', '', false);
		INSERT INTO notification_variants (type, channel, title, summary, link) VALUES ('club.boxed', 'inbox', 'Kutulu', '', ''), ('club.inbox-only', 'inbox', 'Kutu', '', '')`); err != nil {
		w.t.Fatal(err)
	}
}

// closed turns the announcements off at the addresses, ago before now.
func (w *notificationWorld) closed(ago string, addresses ...string) {
	w.t.Helper()
	if _, err := w.store.Conn.Exec(context.Background(), `INSERT INTO mail_unsubscribes (address, stream, source, created_at)
		SELECT unnest($1::text[]), 'duyuru', 'link', now() - $2::text::interval`, addresses, ago); err != nil {
		w.t.Fatal(err)
	}
}

// A member who has no account is a recipient by address alone, once however
// often it is named: with SkyNotify's own way out, also while every such mail
// needs one, and without a mail once they took it.
func TestAnOptionalMailGoesToAnAddressWithoutAnAccount(t *testing.T) {
	w := newNotificationWorld(t, mailer.WithSendLanes(mailer.SendLanes{Purpose: true}), mailer.WithPreferenceGate(mailer.PreferenceGate{On: true}))
	w.seedRenewal()
	w.closed("2 hours", "kapali@example.net")
	token := bearer(t, coreService, true, coreRoles...)
	guest := func(email string) map[string]any {
		return map[string]any{"email": email, "name": "Elif Ak", "allowed_channels": []string{"email"}}
	}
	s := w.post(token, "renewal-1", notification("club.membership-renewal", guest("elif@example.net"), guest("ELIF@example.net"), guest("kapali@example.net")))
	if s.status != fiber.StatusCreated || s.result.Recipients != 2 || s.result.Duplicates != 1 || s.result.Channels["email"].Queued != 1 {
		t.Fatalf("status %d %s", s.status, s.raw)
	}
	link, _ := addressLink("elif@example.net")
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE recipient_email = 'elif@example.net' AND recipient_sub IS NULL AND recipient_full_name = 'Elif Ak'
		AND status = 'pending' AND list_unsubscribe_url = $1 AND body = 'Kapat: ' || $1`, link); n != 1 {
		t.Error("the mail to the address has not SkyNotify's link")
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE recipient_email = 'kapali@example.net' AND status = 'failed' AND error = 'suppressed: unsubscribed'`); n != 1 {
		t.Error("an address that left is not passed over")
	}

	// Without an account they are no one person: what one of them left closes
	// nothing to another.
	mert := guest("mert@example.net")
	mert["account_addresses"] = []string{"kapali@example.net"}
	if s := w.post(token, "renewal-guests", notification("club.membership-renewal", mert, guest("selin@example.net"))); s.status != fiber.StatusCreated || s.result.Channels["email"].Queued != 2 {
		t.Errorf("two without an account: %d %s", s.status, s.raw)
	}

	linked := guest("elif@example.net")
	linked["unsubscribe_url"] = link
	for name, tc := range map[string]struct {
		kind string
		to   map[string]any
		code string
	}{
		"a required type":         {"core.certificate", guest("elif@example.net"), "notification.sub_required"},
		"a type without e-mail":   {"club.inbox-only", guest("elif@example.net"), "notification.sub_required"},
		"a link of the caller's":  {"club.membership-renewal", linked, "notification.unsubscribe_url_not_allowed"},
		"neither sub nor address": {"club.membership-renewal", map[string]any{"allowed_channels": []string{"email"}}, "validation.error"},
	} {
		s := w.post(token, "renewal-"+strings.ReplaceAll(name, " ", "-"), notification(tc.kind, tc.to))
		if s.status != fiber.StatusBadRequest || s.error.Code != tc.code {
			t.Errorf("%s: %d %s, want 400 %s", name, s.status, s.raw, tc.code)
		}
	}

	// No way out, no mail: the caller tries again.
	app := fiber.New(fiber.Config{ErrorHandler: errorHandler, StructValidator: validator.NewStructValidator()})
	auth := middlewares.NewAuthMiddleware("skynotify", claimsUserinfo(t), middlewares.AudienceOff)
	registerNotificationRoutes(protectedAPI(app, auth, nil), auth,
		handlers.NewNotificationHandler(w.store, mailer.NewMailer(w.store, mailer.SMTPConfig{}, mailer.SenderOn), w.people))
	w.app = app
	if s := w.post(token, "renewal-2", notification("club.membership-renewal", guest("zeynep@example.org"))); s.status != fiber.StatusServiceUnavailable || s.error.Code != "notification.unsubscribe_link_unavailable" {
		t.Errorf("without a link: %d %s", s.status, s.raw)
	}
}

// A type that has an inbox too reaches somebody without an account by e-mail
// alone: they have no inbox and no phone, and the others are not refused.
func TestSomebodyWithoutAnAccountGetsTheEmailOfATypeWithAnInbox(t *testing.T) {
	w := newNotificationWorldWithPush(t, push.On)
	w.seedRenewal()
	all := []string{"email", "inbox", "push"}
	s := w.post(bearer(t, coreService, true, coreRoles...), "boxed-1", notification("club.boxed",
		map[string]any{"email": "elif@example.net", "name": "Elif Ak", "allowed_channels": all}, recipient(personAyse, "", all...)))
	if s.status != fiber.StatusCreated {
		t.Fatalf("status %d %s", s.status, s.raw)
	}
	email, inbox, phone := s.result.Channels["email"], s.result.Channels["inbox"], s.result.Channels["push"]
	if email.Queued != 2 || inbox.Queued != 1 || inbox.Skipped["unknown_person"] != 1 || phone.Skipped["unknown_person"] != 1 {
		t.Errorf("%s, want both mailed, one inbox item and no push for the address", s.raw)
	}
	if n := w.count(`SELECT count(*) FROM inbox_items WHERE user_id = $1`, uuid.Nil); n != 0 {
		t.Error("an inbox item was written for nobody")
	}
}

// foundAccounts is a Keycloak that has an account for the addresses.
type foundAccounts map[string]uuid.UUID

func (a foundAccounts) VerifiedAccountByEmail(_ context.Context, address string) (*uuid.UUID, error) {
	if sub, ok := a[address]; ok {
		return &sub, nil
	}
	return nil, nil
}

// With tracking and the bulk preference check on too, as when Keycloak has an
// account for the address by now, the mail to an address stays the address's:
// SkyNotify's link, and none once they took it, before it was queued or after.
func TestATrackedOptionalMailToAnAddressObeysItsRecord(t *testing.T) {
	prefs := &routePreferences{}
	w := newNotificationWorld(t, mailer.WithSendLanes(mailer.SendLanes{Purpose: true}), mailer.WithPreferenceGate(mailer.PreferenceGate{On: true}),
		mailer.WithTracking(mailer.Tracking{
			Config: tracking.Config{Mode: tracking.ModeOn, Operator: tracking.ModeOn, System: tracking.ModeOn,
				BaseURL: "https://api.example.test/api/skynotify", CoreURL: "http://core.invalid"},
			Preferences: prefs, Accounts: foundAccounts{"elif@example.net": personAyse, "kapali@example.net": personMehmet},
		}))
	prefs.store = w.store
	w.seedRenewal()
	w.closed("2 hours", "kapali@example.net")
	guest := func(email string) map[string]any {
		return map[string]any{"email": email, "name": "Elif Ak", "allowed_channels": []string{"email"}}
	}
	s := w.post(bearer(t, coreService, true, coreRoles...), "renewal-tracked", notification("club.membership-renewal", guest("elif@example.net"), guest("kapali@example.net")))
	if s.status != fiber.StatusCreated || s.result.Channels["email"].Queued != 1 {
		t.Fatalf("status %d %s", s.status, s.raw)
	}
	link, _ := addressLink("elif@example.net")
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE recipient_email = 'elif@example.net' AND recipient_sub IS NULL AND status = 'pending' AND list_unsubscribe_url = $1`, link); n != 1 {
		t.Error("the mail to the address has not SkyNotify's link")
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE recipient_email = 'kapali@example.net' AND status = 'failed' AND error = 'suppressed: unsubscribed'`); n != 1 {
		t.Error("an address that left is not passed over")
	}
	w.closed("0 seconds", "elif@example.net")
	if _, err := w.store.Conn.Exec(t.Context(), `UPDATE mail_queue SET status = 'processing', claimed_at = now(), claimed_by = 'test' WHERE status = 'pending'`); err != nil {
		t.Fatal(err)
	}
	var id uuid.UUID
	if err := w.store.Conn.QueryRow(t.Context(), `SELECT id FROM mail_queue WHERE status = 'processing'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if left, err := w.store.GetUnsubscribedClaimedRows(t.Context(), database.GetUnsubscribedClaimedRowsParams{Ids: []uuid.UUID{id}, ClaimedBy: "test"}); err != nil || len(left) != 1 {
		t.Errorf("who left once it was queued: %+v, %v", left, err)
	}
}

// Whoever turned the announcements off at any address of theirs gets none at
// the account's, until they turn them on themselves again.
func TestAnAddressOfTheAccountThatLeftHoldsAnOptionalMail(t *testing.T) {
	w := newNotificationWorld(t)
	w.seedRenewal()
	w.closed("2 hours", "ayse.eski@example.net", "mehmet@example.com")
	token := bearer(t, coreService, true, coreRoles...)
	ayse, mehmet := recipient(personAyse, "", "email"), recipient(personMehmet, "", "email")
	ayse["account_addresses"] = []string{"ayse@example.com", "Ayse.Eski@example.net"}
	for i, step := range []struct {
		turnedOn      time.Time
		goes, skipped int
	}{
		{time.Time{}, 0, 1},
		{time.Now().Add(-3 * time.Hour), 0, 1},
		{time.Now().Add(-time.Hour), 2, 0},
	} {
		if !step.turnedOn.IsZero() {
			ayse["turned_on_at"], mehmet["turned_on_at"] = step.turnedOn, step.turnedOn
		}
		s := w.post(token, fmt.Sprintf("renewal-on-%d", i), notification("club.membership-renewal", ayse, mehmet))
		if email := s.result.Channels["email"]; s.status != fiber.StatusCreated || email.Queued != step.goes || email.Skipped["unsubscribed"] != step.skipped {
			t.Errorf("step %d: %d %s, want %d queued and %d skipped", i, s.status, s.raw, step.goes, step.skipped)
		}
	}
	raw, err := json.Marshal(requests.NotificationRecipient{Sub: personAyse})
	if err != nil || strings.Contains(string(raw), "turned_on_at") || strings.Contains(string(raw), "account_addresses") {
		t.Errorf("the empty fields change a retry's digest: %s %v", raw, err)
	}
}
