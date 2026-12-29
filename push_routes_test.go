package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/skynotify-backend/internal/accessgate"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/keycloak"
	"github.com/skylab-kulubu/skynotify-backend/internal/push"
)

// The push channel (docs/push.md): POST /v1/notifications writes a delivery
// for each phone of each person it reaches. Nothing sends them.

// newPushWorld has the optional event.reminder go by e-mail, inbox and push,
// and the required event.door-staff-added and team.joined by inbox and push.
func newPushWorld(t *testing.T, mode push.Mode) *notificationWorld {
	t.Helper()
	w := newInboxWorldWithPush(t, mode)
	w.exec(`
		INSERT INTO notification_types (key, category, required, default_channels, lane)
		VALUES ('event.door-staff-added', NULL, true, '{inbox}', 'system');
		INSERT INTO notification_variants (type, channel, title, summary, link)
		VALUES ('event.door-staff-added', 'inbox', 'Kapı görevlisi oldun: {{.EventName}}', '', '')`)
	w.exec(`UPDATE notification_types SET default_channels = default_channels || '{push}' WHERE 'inbox' = ANY (default_channels)`)
	return w
}

func (w *notificationWorld) exec(sql string, args ...any) {
	w.t.Helper()
	if _, err := w.store.Conn.Exec(context.Background(), sql, args...); err != nil {
		w.t.Fatal(err)
	}
}

// phone registers a phone of the person that may show what permission says.
func (w *notificationWorld) phone(person uuid.UUID, permission string) uuid.UUID {
	w.t.Helper()
	id := uuid.New()
	w.register(person, id, permission)
	return id
}

func (w *notificationWorld) register(person, id uuid.UUID, permission string) {
	w.t.Helper()
	if _, err := w.store.RegisterDevice(context.Background(), database.UpsertDeviceRegistrationParams{
		ID: id, UserID: person, App: "skyapp", Platform: "ios", TokenKind: "fid", Token: id.String(), OsPermission: permission,
	}); err != nil {
		w.t.Fatal(err)
	}
}

// joined is the required type that goes by inbox and push only.
func joined(recipients ...map[string]any) map[string]any {
	return map[string]any{"type": "event.door-staff-added", "recipients": recipients, "variables": map[string]any{"EventName": "Kodlama Gecesi"}}
}

func teamJoined(recipients ...map[string]any) map[string]any {
	return map[string]any{"type": "team.joined", "recipients": recipients, "variables": map[string]any{"Team": "SKY SEC"}}
}

// The app has a channel, and core a preference, only for event types: push
// added to any other type writes no delivery, and the answer says why.
func TestPushOfATypeThePhonesDoNotKnow(t *testing.T) {
	w := newPushWorld(t, push.On)
	w.phone(personAyse, "granted")
	result := w.send("team", teamJoined(recipient(personAyse, "", "push"), recipient(personMehmet, "")))
	want := handlers.ChannelResult{Skipped: map[string]int{"type_unsupported": 1, "not_allowed": 1}}
	if got := result.Channels["push"]; !reflect.DeepEqual(got, want) || result.Channels["inbox"].Queued != 2 {
		t.Errorf("result %+v", result)
	}
	if n := w.count(`SELECT count(*) FROM push_deliveries`); n != 0 || w.people.asked != 0 {
		t.Errorf("%d deliveries, Keycloak asked %d times", n, w.people.asked)
	}
}

// Each phone that may show it gets one delivery with the person's inbox
// item's text; everyone else is counted with the reason. A retry writes no
// second one.
func TestPushWritesADeliveryForEachPhone(t *testing.T) {
	w := newPushWorld(t, push.On)
	w.phone(personAyse, "granted")
	w.phone(personAyse, "provisional")
	w.phone(personAyse, "denied")
	w.phone(personMehmet, "granted")
	w.phone(personNoMail, "denied")
	w.phone(personOff, "granted")
	w.phone(personGone, "unknown")

	body := reminder("evt-9",
		recipient(personAyse, "ayse@example.com", "email", "push"),
		recipient(personMehmet, "mehmet@example.com", "email"), // push turned off
		recipient(personZeynep, "zeynep@example.com", "push"),  // no phone
		recipient(personNoMail, "", "push"),
		recipient(personOff, "", "push"),
		recipient(personGone, "", "push"))
	result := w.send("push-1", body)
	want := handlers.ChannelResult{Queued: 1, Skipped: map[string]int{"not_allowed": 1, "no_device": 1, "permission_denied": 1, "disabled": 1, "unknown_person": 1}}
	if got := result.Channels["push"]; !reflect.DeepEqual(got, want) {
		t.Errorf("push %+v, want %+v", got, want)
	}
	if email, inbox := result.Channels["email"], result.Channels["inbox"]; email.Queued != 2 || inbox.Queued != 6 {
		t.Errorf("email %+v inbox %+v", email, inbox)
	}
	// Only whose phone could show it: Ayşe, the disabled and the unknown.
	if w.people.asked != 3 {
		t.Errorf("Keycloak asked %d times, want 3", w.people.asked)
	}

	item := w.inbox(personAyse, "").Items[0]
	rows, err := w.store.Conn.Query(context.Background(), `
		SELECT p.title, p.body, p.data, p.status, p.user_id = d.user_id, p.expires_at = p.created_at + interval '3 days'
		FROM push_deliveries p JOIN device_registrations d ON d.id = p.device_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for ; rows.Next(); n++ {
		var title, text, status string
		var data map[string]string
		var owner, threeDays bool
		if err := rows.Scan(&title, &text, &data, &status, &owner, &threeDays); err != nil {
			t.Fatal(err)
		}
		if title != "Kodlama Gecesi yarın" || text != "Saat 19.00" || status != "pending" || !owner || !threeDays ||
			!reflect.DeepEqual(data, map[string]string{"type": "event.reminder", "inbox_id": item.ID.String(), "link": "/events/evt-9"}) {
			t.Errorf("delivery %q %q %v %s owner %v three days %v", title, text, data, status, owner, threeDays)
		}
	}
	if n != 2 {
		t.Errorf("%d deliveries, want Ayşe's 2", n)
	}

	if again := w.send("push-1", body); !reflect.DeepEqual(again, result) {
		t.Errorf("retry %+v, first %+v", again, result)
	}
	if n := w.count(`SELECT count(*) FROM push_deliveries`); n != 2 {
		t.Errorf("%d deliveries after a retry", n)
	}
}

func newEventMessageWorld(t *testing.T) *notificationWorld {
	t.Helper()
	w := newPushWorld(t, push.On)
	w.exec(`
		INSERT INTO templates (key, name, subject, html_content, plain_text_content, react_email_content, content_sensitive)
		VALUES ('event.message', 'Etkinlik mesajı', '{{.EventName}}: {{.Title}}', '<p>{{.Message}}</p>', '{{.Message}}', '', false);
		INSERT INTO notification_types (key, category, required, default_channels, lane)
		VALUES ('event.message', 'event.messages', false, '{email,inbox,push}', 'system');
		INSERT INTO notification_variants (type, channel, title, summary, link)
		VALUES ('event.message', 'inbox', '{{.EventName}}: {{.Title}}', '{{.Message}}', '/events/{{.EventId}}');`)
	return w
}

func eventMessage(message string, recipients ...map[string]any) map[string]any {
	body := notification("event.message", recipients...)
	body["variables"] = map[string]any{"EventName": "Kodlama Gecesi", "EventId": "evt-9", "Title": "Salon değişti", "Message": message}
	return body
}

// The phone shows the event name and subject above the message preview.
// Only the recipient can open the full text and event link with the inbox ID.
func TestEventMessagePushOpensOnlyTheRecipientsInboxItem(t *testing.T) {
	w := newEventMessageWorld(t)
	w.phone(personAyse, "granted")
	w.phone(personMehmet, "granted")
	message := "Yeni salon bilgisi\n" + strings.Repeat("ş", 300)
	body := eventMessage(message, recipient(personAyse, "", "email", "push"), recipient(personMehmet, "", "push"))
	result := w.send("message-1", body)
	if result.Channels["push"].Queued != 2 || result.Channels["inbox"].Queued != 2 || result.Channels["email"].Queued != 1 {
		t.Fatalf("channels %+v", result.Channels)
	}
	const title = "Kodlama Gecesi: Salon değişti"
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE subject = $1 AND body = $2`, title, message); n != 1 {
		t.Error("the e-mail lost the title or full message")
	}
	expectMissing := func(person, id uuid.UUID) {
		t.Helper()
		status, raw := w.call(personToken(t, person, "skynotify"), fiber.MethodPost, "/v1/me/inbox/"+id.String()+"/read")
		if status != fiber.StatusNotFound || strings.Contains(string(raw), "Salon değişti") ||
			strings.Contains(string(raw), "Yeni salon bilgisi") || strings.Contains(string(raw), "evt-9") {
			t.Errorf("want 404 without message content, got status %d", status)
		}
	}

	for person, other := range map[uuid.UUID]uuid.UUID{personAyse: personMehmet, personMehmet: personAyse} {
		var phoneTitle, text string
		var data map[string]string
		if err := w.store.Conn.QueryRow(context.Background(),
			`SELECT title, body, data FROM push_deliveries WHERE user_id = $1`, person).Scan(&phoneTitle, &text, &data); err != nil {
			t.Fatal(err)
		}
		id, err := uuid.Parse(data["inbox_id"])
		if err != nil || phoneTitle != title || text != string([]rune(message)[:239])+"…" ||
			!reflect.DeepEqual(data, map[string]string{"type": "event.message", "inbox_id": id.String()}) {
			t.Error("want the inbox title, message preview and only the type and inbox ID in data")
		}
		expectMissing(other, id)
		status, item := w.mark(person, id, "read")
		if status != fiber.StatusOK || item.ID != id || item.Type != "event.message" || item.ReadAt == nil ||
			item.Title != title || item.Summary != message || item.Link == nil || *item.Link != "/events/evt-9" {
			t.Errorf("opening the delivery did not return the full inbox item: %d", status)
		}
		w.exec(`DELETE FROM inbox_items WHERE id = $1`, id)
		expectMissing(person, id)
	}
}

func TestEventMessagePushUsesTheInboxTitleLimit(t *testing.T) {
	w := newEventMessageWorld(t)
	w.phone(personAyse, "granted")
	body := eventMessage("Salon 2", recipient(personAyse, "", "push"))
	vars := body["variables"].(map[string]any)
	event, subject := strings.Repeat("İ", 117)+"🚀", strings.Repeat("ğ", 80)
	vars["EventName"], vars["Title"] = event, subject
	result := w.send("title-200", body)
	if n := w.count(`SELECT count(*) FROM push_deliveries p
		JOIN inbox_items i ON i.notification_id = p.notification_id AND i.user_id = p.user_id
		WHERE p.notification_id = $1 AND p.title = i.title AND p.title = $2 AND char_length(p.title) = 200`,
		result.ID, event+": "+subject); n != 1 {
		t.Error("the phone must keep the complete 200-character inbox title")
	}

	vars["Title"] = subject + "ş"
	result = w.send("title-201", body)
	if result.Channels["inbox"].Failed != 1 || result.Channels["push"].Failed != 1 ||
		w.count(`SELECT count(*) FROM push_deliveries WHERE notification_id = $1`, result.ID) != 0 {
		t.Error("an overlong inbox title must not produce a delivery")
	}
}

func TestEventMessagePushPreview(t *testing.T) {
	w := newEventMessageWorld(t)
	w.phone(personAyse, "granted")
	w.phone(personMehmet, "granted")
	w.phone(personZeynep, "denied")
	prefix := strings.Repeat("🪐", 239)
	for _, tc := range []struct{ key, message, want string }{
		{"empty", "", ""},
		{"short", "İkinci kat, 19.00", "İkinci kat, 19.00"},
		{"exact", prefix + "ş", prefix + "ş"},
		{"long", prefix + "şğ", prefix + "…"},
		{"space", strings.Repeat("ş", 238) + " 12", strings.Repeat("ş", 238) + "…"},
		{"newline", strings.Repeat("ş", 236) + " \n\n12", strings.Repeat("ş", 236) + "…"},
		{"around", "\n  İkinci kat \u00a0", "İkinci kat"},
	} {
		body := eventMessage(tc.message, recipient(personAyse, "", "push"),
			recipient(personMehmet, "", []string{}...), recipient(personZeynep, "", "push"))
		result := w.send(tc.key, body)
		if got := result.Channels["push"]; got.Queued != 1 || got.Skipped["not_allowed"] != 1 || got.Skipped["permission_denied"] != 1 {
			t.Fatalf("%s: push %+v", tc.key, got)
		}
		if n := w.count(`SELECT count(*) FROM push_deliveries WHERE notification_id = $1 AND user_id = $2
			AND title = 'Kodlama Gecesi: Salon değişti' AND body = $3`, result.ID, personAyse, tc.want); n != 1 {
			t.Errorf("%s: unexpected event message preview", tc.key)
		}
	}
}

// A retry of a notification leaves the delivery it wrote as it is.
func TestEventMessagePushRetryKeepsAnEarlierDelivery(t *testing.T) {
	w := newEventMessageWorld(t)
	w.phone(personAyse, "granted")
	body := eventMessage("Salon 2", recipient(personAyse, "", "push"))
	first := w.send("earlier-message", body)
	w.exec(`UPDATE push_deliveries SET title = 'Önceki başlık', body = '' WHERE notification_id = $1`, first.ID)
	again := w.send("earlier-message", body)
	if again.ID != first.ID || w.count(`SELECT count(*) FROM push_deliveries WHERE title = 'Önceki başlık' AND body = ''`) != 1 {
		t.Error("a retry wrote over the first delivery")
	}
}

// Push looks at allowed_channels for a required type too, and a request that
// does not carry them, as core sends today, goes nowhere by push; e-mail and
// the inbox are as they were.
func TestPushOfARequiredTypeNeedsThePersonsPermission(t *testing.T) {
	w := newPushWorld(t, push.On)
	w.phone(personAyse, "granted")
	w.phone(personMehmet, "granted")

	result := w.send("joined-today", joined(recipient(personAyse, ""), recipient(personMehmet, "")))
	if got := result.Channels["push"]; got.Queued != 0 || got.Skipped["not_allowed"] != 2 || result.Channels["inbox"].Queued != 2 {
		t.Errorf("without allowed_channels: %+v", result)
	}
	if w.people.asked != 0 {
		t.Errorf("Keycloak asked %d times for people push does not go to", w.people.asked)
	}
	result = w.send("joined-push", joined(recipient(personAyse, "", "push"), recipient(personMehmet, "", []string{}...)))
	if got := result.Channels["push"]; got.Queued != 1 || got.Skipped["not_allowed"] != 1 || result.Channels["inbox"].Queued != 2 {
		t.Errorf("with allowed_channels: %+v", result)
	}
}

// What core sends today, no push in allowed_channels and none at all for a
// required type, gets the same e-mail and inbox from a type with push as from
// one without, and no push.
func TestTodaysRequestIsAnsweredTheSameByATypeWithPush(t *testing.T) {
	type outcome struct {
		Answers, Mails, Items []string
	}
	var got []outcome
	for _, w := range []*notificationWorld{newInboxWorld(t), newPushWorld(t, push.On)} {
		w.phone(personAyse, "granted")
		w.phone(personNoMail, "granted")
		w.phone(personBroken, "granted")
		var o outcome
		send := func(key string, body map[string]any) {
			result := w.send(key, body)
			if p, ok := result.Channels["push"]; ok && !reflect.DeepEqual(p, handlers.ChannelResult{Skipped: map[string]int{"not_allowed": result.Recipients}}) {
				t.Errorf("%s: push %+v", key, p)
			}
			delete(result.Channels, "push")
			result.ID = uuid.Nil
			for channel, c := range result.Channels {
				c.TaskID = nil
				result.Channels[channel] = c
			}
			raw, _ := json.Marshal(result)
			o.Answers = append(o.Answers, string(raw))
		}
		send("optional", reminder("evt-1", recipient(personAyse, "", "email"), recipient(personMehmet, "mehmet@example.com", []string{}...), recipient(personNoMail, "", "email")))
		w.exec(`UPDATE notification_types SET required = true WHERE key = 'event.reminder'`)
		send("required", reminder("evt-2", recipient(personAyse, ""), recipient(personMehmet, "mehmet@example.com", []string{}...), recipient(personOff, "")))
		// Keycloak does not answer for this one, and is not asked.
		send("inbox-only", teamJoined(recipient(personBroken, ""), recipient(personAyse, "")))
		for sql, into := range map[string]*[]string{
			`SELECT recipient_email || ' ' || subject || ' ' || priority FROM mail_queue ORDER BY 1`:         &o.Mails,
			`SELECT user_id || ' ' || title || ' ' || COALESCE(link, '') FROM inbox_items ORDER BY 1, title`: &o.Items,
		} {
			rows, err := w.store.Conn.Query(context.Background(), sql)
			if err != nil {
				t.Fatal(err)
			}
			if *into, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
				t.Fatal(err)
			}
		}
		if n := w.count(`SELECT count(*) FROM push_deliveries`); n != 0 {
			t.Errorf("%d push deliveries", n)
		}
		got = append(got, o)
	}
	if len(got[0].Mails) != 3 || len(got[0].Items) != 8 || !reflect.DeepEqual(got[0], got[1]) {
		t.Errorf("without push %+v\nwith push    %+v", got[0], got[1])
	}
}

// When Keycloak does not answer a lookup only push needs, that person's push
// is left out and the rest goes; after three it is asked about nobody else.
// The e-mail's lookup still keeps nothing when it fails.
func TestPushDoesNotHoldTheOtherChannelsBack(t *testing.T) {
	w := newPushWorld(t, push.On)
	w.phone(personBroken, "granted")
	w.phone(personAyse, "granted")
	body := reminder("evt-9", recipient(personBroken, "broken@example.com", "email", "push"), recipient(personAyse, "", "email", "push"))
	first := w.send("push-directory", body)
	if got := first.Channels["push"]; !reflect.DeepEqual(got, handlers.ChannelResult{Queued: 1, Skipped: map[string]int{"directory_unavailable": 1}}) ||
		first.Channels["email"].Queued != 2 || first.Channels["inbox"].Queued != 2 {
		t.Errorf("a lookup for push failed: %+v", first)
	}
	if w.people.asked != 2 {
		t.Errorf("Keycloak asked %d times, want once a person", w.people.asked)
	}
	if again := w.send("push-directory", body); !reflect.DeepEqual(again, first) {
		t.Errorf("retry %+v, first %+v", again, first)
	}

	before := w.count(`SELECT count(*) FROM notifications`)
	s := w.post(bearer(t, coreService, true, coreRoles...), "email-directory",
		reminder("evt-9", recipient(personAyse, "", "email", "push"), recipient(personBroken, "", "email", "push")))
	if s.status != fiber.StatusServiceUnavailable || s.error.Code != "notification.directory_unavailable" || w.count(`SELECT count(*) FROM notifications`) != before {
		t.Errorf("the e-mail's lookup failed: %d %s", s.status, s.raw)
	}

	w = newPushWorld(t, push.On)
	w.people.down = true
	var many []map[string]any
	for range 6 {
		person := uuid.New()
		w.phone(person, "granted")
		many = append(many, recipient(person, "", "push"))
	}
	result := w.send("down", joined(many...))
	if got := result.Channels["push"]; got.Queued != 0 || got.Skipped["directory_unavailable"] != 6 || result.Channels["inbox"].Queued != 6 || w.people.asked != 3 {
		t.Errorf("Keycloak down: %+v, asked %d times", result, w.people.asked)
	}
}

// A Keycloak that takes the request and does not answer holds a lookup for
// push only for its budget; the e-mail and the inbox go.
func TestPushDoesNotWaitForAKeycloakThatHangs(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(func() { close(release); server.Close() })
	w := newPushWorld(t, push.On)
	w.people.keycloak = keycloak.NewClient(server.URL+"/realms/e-skylab", "", "skynotify", "test")
	w.phone(personAyse, "granted")
	started := time.Now()
	result := w.send("hangs", reminder("evt-9", recipient(personAyse, "ayse@example.com", "email", "push")))
	if took := time.Since(started); took > 10*time.Second {
		t.Errorf("answered after %s", took)
	}
	if got := result.Channels["push"]; !reflect.DeepEqual(got, handlers.ChannelResult{Skipped: map[string]int{"directory_unavailable": 1}}) ||
		result.Channels["email"].Queued != 1 || result.Channels["inbox"].Queued != 1 {
		t.Errorf("result %+v", result)
	}
}

// A person whose account core is erasing gets no push either, and Keycloak,
// which still has them, is not asked.
func TestNoPushToAPersonBeingErased(t *testing.T) {
	w := newPushWorld(t, push.On)
	w.phone(personAyse, "granted")
	w.phone(personMehmet, "granted")
	if err := accessgate.BlockErasure(context.Background(), w.store.Conn, personAyse.String(), accessgate.SourceCoreEvent, time.Now()); err != nil {
		t.Fatal(err)
	}
	result := w.send("erased", joined(recipient(personAyse, "", "push"), recipient(personMehmet, "", "push")))
	if got := result.Channels["push"]; !reflect.DeepEqual(got, handlers.ChannelResult{Queued: 1, Skipped: map[string]int{"disabled": 1}}) || w.people.asked != 1 {
		t.Errorf("push %+v, Keycloak asked %d times", got, w.people.asked)
	}
	if n := w.count(`SELECT count(*) FROM push_deliveries WHERE user_id = $1`, personAyse); n != 0 {
		t.Errorf("%d deliveries to a person being erased", n)
	}
}

// A request sent again after a mode change must not rewrite the first
// delivery, nor one that was only to be checked.
func TestPushDeliveryModeFollowsWriter(t *testing.T) {
	w := newPushWorld(t, push.Validate)
	w.phone(personAyse, "granted")
	body := joined(recipient(personAyse, "", "push"))
	check := w.send("check", body)
	w.app = notificationApp(t, w.store, w.people, push.On)
	if again := w.send("check", body); !reflect.DeepEqual(again, check) {
		t.Fatal("on did not replay the validation result")
	}
	send := w.send("send", body)
	w.app = notificationApp(t, w.store, w.people, push.Off)
	if again := w.send("send", body); !reflect.DeepEqual(again, send) {
		t.Fatal("off did not replay the original send result")
	}
	w.send("off", body)
	if w.count(`SELECT count(*) FROM push_deliveries`) != 2 ||
		w.count(`SELECT count(*) FROM push_deliveries WHERE status = 'pending' AND attempts = 0
			AND ((notification_id = $1 AND delivery_mode = 'validate') OR (notification_id = $2 AND delivery_mode = 'on'))`,
			check.ID, send.ID) != 2 {
		t.Error("want just the two pending deliveries in their original modes")
	}
}

// Off, the default: a type with push writes no delivery, asks nobody and
// does not fail; its e-mail and inbox, and a type without push, are the same
// as on.
func TestPushOffWritesNothingAndChangesNothingElse(t *testing.T) {
	answers := map[push.Mode]map[string]string{}
	for _, mode := range []push.Mode{push.Off, push.On} {
		w := newPushWorld(t, mode)
		w.phone(personAyse, "granted")
		answer := func(key string, body map[string]any) (handlers.NotificationResult, string) {
			result := w.send(key, body)
			others := result
			others.ID, others.Channels = uuid.Nil, map[string]handlers.ChannelResult{}
			for channel, outcome := range result.Channels {
				if channel != "push" {
					outcome.TaskID = nil
					others.Channels[channel] = outcome
				}
			}
			raw, _ := json.Marshal(others)
			return result, string(raw)
		}
		result, withPush := answer("with", reminder("evt-1", recipient(personAyse, "ayse@example.com", "email", "push"), recipient(personMehmet, "mehmet@example.com", "push")))
		plain, without := answer("without", notification("event.cancelled", recipient(personAyse, "ayse@example.com", "email", "push")))
		answers[mode] = map[string]string{"with": withPush, "without": without}
		if _, ok := plain.Channels["push"]; ok {
			t.Errorf("%s: a type without push answers it: %+v", mode, plain)
		}
		if mode == push.On {
			continue
		}
		if got := result.Channels["push"]; !reflect.DeepEqual(got, handlers.ChannelResult{Skipped: map[string]int{"push_off": 2}}) {
			t.Errorf("off: push %+v", got)
		}
		if n := w.count(`SELECT count(*) FROM push_deliveries`); n != 0 || w.people.asked != 0 {
			t.Errorf("off: %d deliveries, Keycloak asked %d times", n, w.people.asked)
		}
	}
	if !reflect.DeepEqual(answers[push.Off], answers[push.On]) {
		t.Errorf("off %v\non  %v", answers[push.Off], answers[push.On])
	}
}

// A long text is cut to 240 characters, a delivery goes no later than its
// notification, and a text that does not render reaches no phone.
func TestAPushDeliveryIsShortAndEndsWithItsNotification(t *testing.T) {
	w := newPushWorld(t, push.Validate)
	w.phone(personAyse, "granted")
	body := reminder("evt-1", recipient(personAyse, "ayse@example.com", "push"))
	body["variables"].(map[string]any)["StartsAt"] = strings.Repeat("ş", 300)
	body["expires_at"] = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	if got := w.send("long", body).Channels["push"]; got.Queued != 1 {
		t.Fatalf("push %+v", got)
	}
	if n := w.count(`SELECT count(*) FROM push_deliveries p JOIN inbox_items i ON i.notification_id = p.notification_id
		WHERE p.body = 'Saat ' || repeat('ş', 234) || '…' AND char_length(p.body) = 240 AND p.expires_at = i.expires_at`); n != 1 {
		t.Errorf("the delivery is not cut to 240 characters, or outlives its notification")
	}

	body = reminder("a b", recipient(personAyse, "ayse@example.com", "push"))
	result := w.send("broken", body)
	if got := result.Channels["push"]; got.Queued != 0 || got.Failed != 1 || result.Channels["inbox"].Failed != 1 {
		t.Errorf("a text that does not render: %+v", result)
	}
}

// A phone that changes accounts, or is deleted, takes no waiting delivery of
// the old account along.
func TestADeviceThatChangesAccountsLeavesItsDeliveriesBehind(t *testing.T) {
	w := newPushWorld(t, push.On)
	moved, kept, gone := w.phone(personAyse, "granted"), w.phone(personAyse, "granted"), w.phone(personAyse, "granted")
	w.send("joined-1", joined(recipient(personAyse, "", "push")))
	if n := w.count(`SELECT count(*) FROM push_deliveries`); n != 3 {
		t.Fatalf("%d deliveries, want 3", n)
	}
	w.register(personAyse, kept, "granted") // the app opened again
	w.register(personMehmet, moved, "granted")
	if err := w.store.DeleteDevice(context.Background(), database.DeleteDeviceParams{ID: gone, UserID: personAyse}); err != nil {
		t.Fatal(err)
	}
	if all, own := w.count(`SELECT count(*) FROM push_deliveries`), w.count(`SELECT count(*) FROM push_deliveries WHERE device_id = $1 AND user_id = $2`, kept, personAyse); all != 1 || own != 1 {
		t.Errorf("%d deliveries left, %d on the phone that stayed; want 1 and 1", all, own)
	}
}

// A phone being deleted while a notification is written is left out: the
// request neither waits for it nor fails.
func TestAPhoneBeingDeletedIsLeftOut(t *testing.T) {
	w := newPushWorld(t, push.On)
	gone := w.phone(personAyse, "granted")
	ctx := context.Background()
	tx, err := w.store.Conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `DELETE FROM device_registrations WHERE id = $1`, gone); err != nil {
		t.Fatal(err)
	}
	result := w.send("joined-1", joined(recipient(personAyse, "", "push")))
	if got := result.Channels["push"]; got.Queued != 0 || got.Skipped["no_device"] != 1 || result.Channels["inbox"].Queued != 1 {
		t.Errorf("result %+v", result)
	}
}

// The sweep closes what is past its expiry, but not what is being sent, and
// deletes what ended 7 days ago.
func TestThePushSweepClosesExpiredAndDeletesOldDeliveries(t *testing.T) {
	w := newPushWorld(t, push.On)
	ctx := context.Background()
	for range 5 {
		w.phone(personAyse, "granted")
	}
	w.send("joined-1", joined(recipient(personAyse, "", "push")))
	w.exec(`WITH n AS (SELECT id, row_number() OVER (ORDER BY id) AS n FROM push_deliveries)
		UPDATE push_deliveries p SET
			title       = 'n' || n.n,
			created_at  = now() - CASE WHEN n.n IN (1, 2) THEN interval '2 days' ELSE interval '20 days' END,
			expires_at  = CASE WHEN n.n IN (1, 2) THEN now() - interval '1 minute' ELSE now() - interval '17 days' END,
			lease_until = CASE WHEN n.n = 2 THEN now() + interval '1 minute' END,
			status      = CASE WHEN n.n IN (4, 5) THEN 'sent' ELSE 'pending' END,
			done_at     = CASE n.n WHEN 4 THEN now() - interval '6 days' WHEN 5 THEN now() - interval '8 days' END
		FROM n WHERE n.id = p.id`)
	if n, err := w.store.ExpirePushDeliveries(ctx, time.Now()); err != nil || n != 2 {
		t.Errorf("expired %d %v, want 2", n, err)
	}
	if n, err := w.store.DeleteDonePushDeliveries(ctx, time.Now()); err != nil || n != 1 {
		t.Errorf("deleted %d %v, want 1", n, err)
	}
	if n := w.count(`SELECT count(*) FROM push_deliveries WHERE (title, status) IN (('n1', 'expired'), ('n2', 'pending'), ('n3', 'expired'), ('n4', 'sent'))`); n != 4 {
		t.Errorf("%d rows as expected, want 4", n)
	}
}

// A stored text a phone may not show, from before the rule, reaches the inbox
// and no phone; with push off the answer is what it was.
func TestATextAPhoneMayNotShowIsNotPushed(t *testing.T) {
	for mode, reason := range map[push.Mode]string{push.On: "text_not_allowed", push.Off: "push_off"} {
		w := newPushWorld(t, mode)
		w.phone(personAyse, "granted")
		w.exec(`UPDATE notification_variants SET summary = '{{index . "TicketCode"}}' WHERE type = 'event.reminder'`)
		body := reminder("evt-1", recipient(personAyse, "ayse@example.com", "email", "push"))
		body["variables"].(map[string]any)["TicketCode"] = "K7M2"
		result := w.send("old-text", body)
		if got := result.Channels["push"]; !reflect.DeepEqual(got, handlers.ChannelResult{Skipped: map[string]int{reason: 1}}) {
			t.Errorf("%s: push %+v, want %s", mode, got, reason)
		}
		if result.Channels["email"].Queued != 1 || result.Channels["inbox"].Queued != 1 || w.inbox(personAyse, "").Items[0].Summary != "K7M2" {
			t.Errorf("%s: the other channels: %+v", mode, result)
		}
		if n := w.count(`SELECT count(*) FROM push_deliveries`); n != 0 || w.people.asked != 0 {
			t.Errorf("%s: %d deliveries, Keycloak asked %d times", mode, n, w.people.asked)
		}
	}
}

// The account's and the tasks' types go to a phone only where core says so: a
// core without the phone preferences, or with them off, sends no push among
// the channels and nothing changes. A task's title, in the inbox text's
// summary, holds the push back no more: the phone gets a fixed sentence.
func TestPushOfTheAccountAndTheTasks(t *testing.T) {
	w := newPushWorld(t, push.On)
	w.exec(`
		INSERT INTO notification_types (key, category, required, default_channels, lane)
		VALUES ('club.app-role', NULL, true, '{inbox,push}', 'system'),
		       ('team.task.assigned', 'team.calisma', false, '{inbox,push}', 'system');
		INSERT INTO notification_variants (type, channel, title, summary, link)
		VALUES ('club.app-role', 'inbox', 'Uygulama yetkin değişti', '{{.AppName}} · {{.RoleName}} rolü {{if eq .Action "added"}}verildi{{else}}kaldırıldı{{end}}', 'https://my.yildizskylab.com/permissions'),
		       ('team.task.assigned', 'inbox', '{{.TeamName}}: sana görev verildi', '{{.TaskTitle}}', 'https://admin.yildizskylab.com/my-teams/{{.TeamId}}/tasks/{{.TeamTaskId}}')`)
	w.phone(personAyse, "granted")
	for typ, variables := range map[string]map[string]any{
		"club.app-role":      {"AppName": "Formlar", "RoleName": "Yönetici", "Action": "added"},
		"team.task.assigned": {"TeamName": "WEBLAB", "TaskTitle": "Afiş", "TeamId": "0b6f1c1e-6a1a-4c55-9b0e-0f0f0f0f0f0f", "TeamTaskId": "t-1"},
	} {
		send := func(key string, channels ...string) handlers.NotificationResult {
			body := notification(typ, recipient(personAyse, "", channels...))
			body["variables"] = variables
			return w.send(typ+key, body)
		}
		written := func() int { return w.count(`SELECT count(*) FROM push_deliveries WHERE data ->> 'type' = $1`, typ) }
		old := send("old", "email")
		if got := old.Channels["push"]; !reflect.DeepEqual(got, handlers.ChannelResult{Skipped: map[string]int{"not_allowed": 1}}) || written() != 0 {
			t.Errorf("%s, not allowed: %+v, %d deliveries", typ, got, written())
		}
		if got := send("new", "email", "push").Channels["push"]; got.Queued != 1 || written() != 1 {
			t.Errorf("%s, allowed: %+v, %d deliveries", typ, got, written())
		}
	}
}
