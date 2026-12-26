package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/pkg/validator"
)

// typeEditor calls the notification type routes as somebody with a name.
type typeEditor struct {
	t   *testing.T
	app *fiber.App
}

func newTypeEditor(t *testing.T, w *notificationWorld, roles ...string) typeEditor {
	t.Helper()
	app := fiber.New(fiber.Config{ErrorHandler: errorHandler, StructValidator: validator.NewStructValidator()})
	api := app.Group("/v1", func(c fiber.Ctx) error {
		c.Locals("user_id", "sub-"+c.Get("X-Test-Name"))
		c.Locals("user_name", c.Get("X-Test-Name"))
		c.Locals("roles", append([]string{"skynotify:access"}, roles...))
		return c.Next()
	})
	auth := middlewares.NewAuthMiddleware("skynotify", "http://keycloak.invalid/realms/skylab", middlewares.AudienceOff)
	registerNotificationRoutes(api, auth, handlers.NewNotificationHandler(w.store, mailer.NewMailer(w.store, mailer.SMTPConfig{}, mailer.SenderOn), w.people))
	return typeEditor{t: t, app: app}
}

type typeAnswer struct {
	handlers.EditedNotificationType
	apperrors.Problem
	status int
	raw    string
}

func (e typeEditor) do(who, method, path string, body any) typeAnswer {
	e.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			e.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	request := httptest.NewRequest(method, "/v1/notification_types/"+path, reader)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Test-Name", who)
	response, err := e.app.Test(request, fiber.TestConfig{Timeout: 30 * time.Second})
	if err != nil {
		e.t.Error(err)
		return typeAnswer{}
	}
	raw, _ := io.ReadAll(response.Body)
	a := typeAnswer{status: response.StatusCode, raw: string(raw)}
	if a.status == fiber.StatusOK {
		_ = json.Unmarshal(raw, &a.EditedNotificationType)
	} else {
		_ = json.Unmarshal(raw, &a.Problem)
	}
	return a
}

func (e typeEditor) must(who, method, path string, body any) typeAnswer {
	e.t.Helper()
	a := e.do(who, method, path, body)
	if a.status != fiber.StatusOK {
		e.t.Fatalf("%s %s: %d %s, want 200", method, path, a.status, a.raw)
	}
	return a
}

func (e typeEditor) refused(want int, code, who, method, path string, body any) typeAnswer {
	e.t.Helper()
	a := e.do(who, method, path, body)
	if a.status != want || a.Problem.Code != code {
		e.t.Errorf("%s %s %v: %d %s, want %d %s", method, path, body, a.status, a.raw, want, code)
	}
	return a
}

func (e typeEditor) revisions(key string) []handlers.NotificationTypeRevision {
	e.t.Helper()
	a := e.must("Okur", http.MethodGet, key+"/revisions", nil)
	var revisions []handlers.NotificationTypeRevision
	if err := json.Unmarshal([]byte(a.raw), &revisions); err != nil {
		e.t.Fatal(err)
	}
	return revisions
}

const cancelled = "event.cancelled"

func cancelledSeed() map[string]any {
	return map[string]any{
		"category": "events", "required": false, "default_channels": []string{"email", "inbox"}, "lane": "bulk",
		"inbox":            map[string]any{"title": "{{.EventName}} iptal", "summary": "", "link": "/events/{{.EventId}}"},
		"sample_variables": map[string]any{"EventName": "Kodlama Gecesi", "EventId": "evt-1", "Reason": ""},
	}
}

func text(title, summary, link string) map[string]any {
	return map[string]any{"title": title, "summary": summary, "link": link}
}

func TestAnOperatorsInboxTextGoesWithWhatIsSentAfterwards(t *testing.T) {
	w := newNotificationWorld(t)
	e := newTypeEditor(t, w, "skynotify:templates:read", "skynotify:templates:write")
	seeded := e.must("Seed", http.MethodPut, cancelled, cancelledSeed())
	if seeded.Revision != 2 || seeded.OperatorChangedAt != nil || !strings.Contains(seeded.raw, `"sample_variables":{`) {
		t.Fatalf("seed: %s", seeded.raw)
	}
	send := func(key string) {
		body := notification(cancelled, recipient(personAyse, "", "email"))
		body["variables"] = map[string]any{"EventName": "Kodlama Gecesi", "EventId": "evt-1", "Reason": "Hava"}
		if s := w.post(bearer(t, coreService, true, coreRoles...), key, body); s.status != fiber.StatusCreated || s.result.Channels["inbox"].Queued != 1 {
			t.Fatalf("send: %d %s", s.status, s.raw)
		}
	}
	send("once")

	edited := e.must("Ada Operatör", http.MethodPatch, cancelled, map[string]any{
		"revision": seeded.Revision, "inbox": text("İptal: {{.EventName}}", "{{if .Reason}}{{.Reason}}{{end}}", "/events/{{.EventId}}")})
	if edited.Revision != 3 || edited.OperatorChangedAt == nil || edited.OperatorChangedByName == nil || *edited.OperatorChangedByName != "Ada Operatör" ||
		edited.Inbox == nil || edited.Inbox.Title != "İptal: {{.EventName}}" || len(edited.Warnings) != 0 || !slices.Equal(edited.DefaultChannels, []string{"email", "inbox"}) {
		t.Fatalf("PATCH: %s", edited.raw)
	}
	send("twice")
	for _, title := range []string{"Kodlama Gecesi iptal", "İptal: Kodlama Gecesi"} {
		if n := w.count(`SELECT count(*) FROM inbox_items WHERE title = $1`, title); n != 1 {
			t.Errorf("items titled %q = %d, want 1", title, n)
		}
	}

	read := e.must("Okur", http.MethodGet, cancelled, nil)
	if read.Revision != 3 || read.OperatorChangedByName == nil || *read.OperatorChangedByName != "Ada Operatör" {
		t.Errorf("GET: %s", read.raw)
	}
	if list := e.must("Okur", http.MethodGet, "", nil); !strings.Contains(list.raw, `"operator_changed_by_name":"Ada Operatör"`) || !strings.Contains(list.raw, `"operator_changed_by_name":null`) {
		t.Errorf("GET list: %s", list.raw)
	}
	// The same again changes nothing.
	if again := e.must("Ada Operatör", http.MethodPatch, cancelled, map[string]any{"revision": 3, "inbox": edited.Inbox}); again.Revision != 3 {
		t.Errorf("the same text again: %s", again.raw)
	}
}

// Seed, operator, seed: the second seed is refused and writes nothing; forced
// it goes through, and the operator's revision can be restored.
func TestTheSeedDoesNotWriteOverAnOperatorsChange(t *testing.T) {
	w := newNotificationWorld(t)
	e := newTypeEditor(t, w, "skynotify:templates:read", "skynotify:templates:write")
	e.must("Seed", http.MethodPut, cancelled, cancelledSeed())
	if again := e.must("Seed", http.MethodPut, cancelled, cancelledSeed()); again.Revision != 2 {
		t.Fatalf("an unchanged seed made a revision: %s", again.raw)
	}
	e.must("Ada Operatör", http.MethodPatch, cancelled, map[string]any{
		"revision": 2, "default_channels": []string{"inbox"}, "inbox": text("İptal: {{.EventName}}", "", "/events/{{.EventId}}")})

	conflict := e.refused(fiber.StatusConflict, "notification_type.seed_conflict", "Seed", http.MethodPut, cancelled, cancelledSeed())
	if conflict.Params["changed_by_name"] != "Ada Operatör" || conflict.Params["changed_at"] == nil ||
		!strings.Contains(conflict.raw, `"fields":["default_channels","inbox.title"]`) {
		t.Errorf("conflict: %s", conflict.raw)
	}
	if now := e.must("Okur", http.MethodGet, cancelled, nil); now.Revision != 3 || now.Inbox.Title != "İptal: {{.EventName}}" {
		t.Fatalf("a refused seed wrote: %s", now.raw)
	}
	// The sample variables are the seed's own: a refused seed writes them.
	sampled := cancelledSeed()
	sampled["category"], sampled["sample_variables"] = "activities", map[string]any{"EventName": "Kodlama Gecesi", "EventId": "evt-1", "Place": "Davutpaşa"}
	e.refused(fiber.StatusConflict, "notification_type.seed_conflict", "Seed", http.MethodPut, cancelled, sampled)
	if now := e.must("Okur", http.MethodGet, cancelled, nil); now.Revision != 3 || !strings.Contains(string(now.SampleVariables), "Davutpaşa") ||
		now.Inbox.Title != "İptal: {{.EventName}}" || now.OperatorChangedByName == nil || now.Category == nil || *now.Category != "events" {
		t.Fatalf("a refused seed's sample: %s", now.raw)
	}
	e.refused(fiber.StatusBadRequest, "validation.error", "Seed", http.MethodPut, cancelled+"?force=belki", cancelledSeed())

	forced := e.must("Seed", http.MethodPut, cancelled+"?force=true", cancelledSeed())
	if forced.Revision != 4 || forced.OperatorChangedAt != nil || forced.OperatorChangedByName != nil || forced.Inbox.Title != "{{.EventName}} iptal" {
		t.Fatalf("forced: %s", forced.raw)
	}
	e.refused(fiber.StatusBadRequest, "validation.error", "Deniz Okur", http.MethodPost, cancelled+"/revisions/3/restore", map[string]any{})
	if stale := e.refused(fiber.StatusConflict, "notification_type.revision_conflict", "Deniz Okur", http.MethodPost, cancelled+"/revisions/3/restore",
		map[string]any{"revision": 3}); stale.Params["revision"] != float64(4) {
		t.Errorf("a restore from an older revision: %s", stale.raw)
	}
	restored := e.must("Deniz Okur", http.MethodPost, cancelled+"/revisions/3/restore", map[string]any{"revision": 4})
	if restored.Revision != 5 || restored.Inbox.Title != "İptal: {{.EventName}}" || !slices.Equal(restored.DefaultChannels, []string{"inbox"}) ||
		restored.OperatorChangedByName == nil || *restored.OperatorChangedByName != "Deniz Okur" {
		t.Fatalf("restored: %s", restored.raw)
	}
	e.refused(fiber.StatusConflict, "notification_type.seed_conflict", "Seed", http.MethodPut, cancelled, cancelledSeed())

	revisions := e.revisions(cancelled)
	var kinds []string
	for _, r := range revisions {
		kinds = append(kinds, r.Author.Kind)
	}
	if !slices.Equal(kinds, []string{"operator", "seed", "operator", "seed", "seed"}) || !revisions[0].Current || revisions[1].Current ||
		revisions[2].Snapshot.Inbox == nil || revisions[2].Snapshot.Inbox.Title != "İptal: {{.EventName}}" || revisions[2].Author.Name == nil || *revisions[2].Author.Name != "Ada Operatör" {
		t.Errorf("revisions: %+v", revisions)
	}
	// Revision 1 is the type as it was before its first recorded write.
	if first := revisions[4]; first.Revision != 1 || first.Snapshot.Inbox != nil || !slices.Equal(first.Snapshot.DefaultChannels, []string{"email"}) {
		t.Errorf("first revision: %+v", first)
	}

	// A seed that takes the operator's change in is not refused, and the next
	// one is free again; so is one that changes only what is the seed's.
	taken := cancelledSeed()
	taken["default_channels"], taken["inbox"] = []string{"inbox"}, text("İptal: {{.EventName}}", "", "/events/{{.EventId}}")
	taken["category"] = "activities"
	if got := e.must("Seed", http.MethodPut, cancelled, taken); got.Revision != 6 || got.OperatorChangedAt != nil || got.Category == nil || *got.Category != "activities" {
		t.Errorf("the seed took the change in: %s", got.raw)
	}
	e.must("Ada Operatör", http.MethodPatch, cancelled, map[string]any{"revision": 6, "default_channels": []string{"email", "inbox"}})
	taken["default_channels"] = []string{"inbox", "email"}
	if got := e.must("Seed", http.MethodPut, cancelled, taken); got.Revision != 7 || got.OperatorChangedAt != nil {
		t.Errorf("the seed asks for what the operator set: %s", got.raw)
	}
	if got := e.must("Seed", http.MethodPut, cancelled, cancelledSeed()); got.Revision != 8 {
		t.Errorf("the next seed: %s", got.raw)
	}
}

func TestAnOperatorsChangeIsChecked(t *testing.T) {
	w := newNotificationWorld(t)
	e := newTypeEditor(t, w, "skynotify:templates:read", "skynotify:templates:write")
	e.must("Seed", http.MethodPut, cancelled, cancelledSeed())
	patch := func(fields map[string]any) map[string]any {
		fields["revision"] = 2
		return fields
	}

	unknown := e.refused(fiber.StatusUnprocessableEntity, "notification_type.unknown_variable", "Ada", http.MethodPatch, cancelled,
		patch(map[string]any{"inbox": text("{{.EventNam}} iptal", "", "")}))
	if unknown.Params["name"] != "EventNam" || unknown.Params["field"] != "title" {
		t.Errorf("unknown variable: %s", unknown.raw)
	}
	for _, c := range []struct {
		text  map[string]any
		error string
	}{
		{text("x", "", "https://evil.example/{{.EventId}}"), `{"field":"link","code":"link_not_allowed"}`},
		{text("x", "", "{{.EventId}}"), `{"field":"link","code":"link_not_allowed"}`},
		{text("{{.EventName", "", ""), `{"field":"title","code":"syntax"}`},
		{text("{{.Reason}}", "", ""), `{"field":"title","code":"empty"}`},
		{text(strings.Repeat("a", 201), "", ""), `{"field":"title","code":"too_long"}`},
		{text("x", "{{.EventName.Place}}", ""), `{"field":"summary","code":"render"}`},
	} {
		if a := e.refused(fiber.StatusUnprocessableEntity, "notification_type.inbox_variant_invalid", "Ada", http.MethodPatch, cancelled, patch(map[string]any{"inbox": c.text})); !strings.Contains(a.raw, c.error) {
			t.Errorf("%v: %s, want %s", c.text, a.raw, c.error)
		}
	}
	for name, value := range map[string]any{"category": nil, "required": true, "lane": "system", "sample_variables": map[string]any{}} {
		if a := e.refused(fiber.StatusBadRequest, "validation.error", "Ada", http.MethodPatch, cancelled, patch(map[string]any{name: value})); !strings.Contains(a.raw, `{"field":"`+name+`","code":"not_editable"}`) {
			t.Errorf("%s: %s", name, a.raw)
		}
	}
	for _, channels := range [][]string{{}, {"sms"}, {"email", "email"}} {
		e.refused(fiber.StatusBadRequest, "validation.error", "Ada", http.MethodPatch, cancelled, patch(map[string]any{"default_channels": channels}))
	}
	e.refused(fiber.StatusBadRequest, "validation.error", "Ada", http.MethodPatch, cancelled, map[string]any{"default_channels": []string{"email"}})
	e.refused(fiber.StatusBadRequest, "notification_type.inbox_variant_required", "Ada", http.MethodPatch, "event.orphan",
		map[string]any{"revision": 1, "default_channels": []string{"email", "inbox"}})
	e.refused(fiber.StatusNotFound, "server.not_found", "Ada", http.MethodPatch, "event.none", map[string]any{"revision": 1})
	e.refused(fiber.StatusNotFound, "server.not_found", "Ada", http.MethodPost, cancelled+"/revisions/9/restore", map[string]any{"revision": 2})
	e.refused(fiber.StatusNotFound, "server.not_found", "Ada", http.MethodPost, cancelled+"/revisions/son/restore", map[string]any{"revision": 2})
	e.refused(fiber.StatusNotFound, "server.not_found", "Ada", http.MethodGet, "event.none/revisions", nil)
	if now := e.must("Okur", http.MethodGet, cancelled, nil); now.Revision != 2 {
		t.Errorf("a refused change wrote: %s", now.raw)
	}

	// Without sample variables the names cannot be checked; the answer says so.
	unchecked := e.must("Ada", http.MethodPatch, "event.orphan", map[string]any{
		"revision": 1, "default_channels": []string{"email", "inbox"}, "inbox": text("{{.Anything}}", "", "/events")})
	if !slices.Equal(unchecked.Warnings, []string{"no_sample"}) {
		t.Errorf("warnings: %s", unchecked.raw)
	}
	e.refused(fiber.StatusUnprocessableEntity, "notification_type.inbox_variant_invalid", "Ada", http.MethodPatch, "event.orphan",
		map[string]any{"revision": 2, "inbox": text("x", "", "//evil.example")})
}

// A required type keeps e-mail; its inbox goes off and on with its text kept.
// push goes in and out of a type's channels like the others, next to inbox
// only.
func TestAnOperatorAddsPushNextToTheInbox(t *testing.T) {
	w := newNotificationWorld(t)
	e := newTypeEditor(t, w, "skynotify:templates:read", "skynotify:templates:write")
	seeded := e.must("Seed", http.MethodPut, cancelled, cancelledSeed())
	patch := func(revision int, channels ...string) map[string]any {
		return map[string]any{"revision": revision, "default_channels": channels}
	}
	for _, channels := range [][]string{{"push"}, {"email", "push"}} {
		e.refused(fiber.StatusBadRequest, "notification_type.push_requires_inbox", "Ada", http.MethodPatch, cancelled, patch(seeded.Revision, channels...))
	}
	on := e.must("Ada", http.MethodPatch, cancelled, patch(seeded.Revision, "email", "inbox", "push"))
	if !slices.Contains(on.DefaultChannels, "push") {
		t.Fatalf("push on: %s", on.raw)
	}
	e.refused(fiber.StatusBadRequest, "notification_type.push_requires_inbox", "Ada", http.MethodPatch, cancelled, patch(on.Revision, "email", "push"))
	off := e.must("Ada", http.MethodPatch, cancelled, patch(on.Revision, "email", "inbox"))
	back := e.must("Ada", http.MethodPost, cancelled+"/revisions/"+strconv.Itoa(on.Revision)+"/restore", map[string]any{"revision": off.Revision})
	if slices.Contains(off.DefaultChannels, "push") || !slices.Contains(back.DefaultChannels, "push") {
		t.Errorf("push off %s\nrestored %s", off.raw, back.raw)
	}
}

// Push is not opened over a stored text a phone may not show, by a change, a
// restore or the seed, and the type stays as it was; it can always be closed.
func TestPushIsOpenedOnlyWithATextAPhoneMayShow(t *testing.T) {
	w := newNotificationWorld(t)
	e := newTypeEditor(t, w, "skynotify:templates:read", "skynotify:templates:write")
	seed := cancelledSeed()
	seed["inbox"] = text("{{.EventName}} iptal", "{{.Reason}}", "/events/{{.EventId}}")
	e.must("Seed", http.MethodPut, cancelled, seed)
	const problem = `{"field":"summary","code":"not_allowed","name":"Reason"}`
	all := []string{"email", "inbox", "push"}
	unchanged := func(revision int) {
		t.Helper()
		if now := e.must("Okur", http.MethodGet, cancelled, nil); now.Revision != revision {
			t.Errorf("a refused change wrote: %s", now.raw)
		}
	}

	if a := e.refused(fiber.StatusUnprocessableEntity, "notification_type.inbox_variant_invalid", "Ada", http.MethodPatch, cancelled,
		map[string]any{"revision": 2, "default_channels": all}); !strings.Contains(a.raw, problem) {
		t.Errorf("opened over the stored text: %s", a.raw)
	}
	pushed := cancelledSeed()
	pushed["default_channels"], pushed["inbox"] = all, seed["inbox"]
	for _, path := range []string{cancelled, cancelled + "?force=true", "event.new"} {
		if a := e.refused(fiber.StatusBadRequest, "notification_type.inbox_variant_invalid", "Seed", http.MethodPut, path, pushed); a.Params["part"] != "summary" || a.Params["name"] != "Reason" {
			t.Errorf("seeded %s: %s", path, a.raw)
		}
	}
	e.refused(fiber.StatusNotFound, "server.not_found", "Okur", http.MethodGet, "event.new", nil)
	unchanged(2)

	// A type from before the rule: closed as it is, and not opened again.
	w.exec(`UPDATE notification_types SET default_channels = '{email,inbox,push}' WHERE key = 'event.cancelled'`)
	w.exec(`UPDATE notification_type_revisions SET snapshot = jsonb_set(snapshot, '{default_channels}', '["email","inbox","push"]') WHERE type = 'event.cancelled' AND revision = 2`)
	closed := e.must("Ada", http.MethodPatch, cancelled, map[string]any{"revision": 2, "default_channels": []string{"email", "inbox"}})
	if closed.Revision != 3 || closed.Inbox.Summary != "{{.Reason}}" {
		t.Fatalf("push closed: %s", closed.raw)
	}
	if a := e.refused(fiber.StatusUnprocessableEntity, "notification_type.inbox_variant_invalid", "Ada", http.MethodPost, cancelled+"/revisions/2/restore",
		map[string]any{"revision": 3}); !strings.Contains(a.raw, problem) {
		t.Errorf("restored: %s", a.raw)
	}
	unchanged(3)
	e.must("Ada", http.MethodPatch, cancelled, map[string]any{"revision": 3, "default_channels": all, "inbox": text("{{.EventName}} iptal", "", "/events/{{.EventId}}")})
}

func TestARequiredTypeKeepsEmailAndMayDropItsInbox(t *testing.T) {
	w := newNotificationWorld(t)
	e := newTypeEditor(t, w, "skynotify:templates:read", "skynotify:templates:write")
	const certificate = "core.certificate"
	e.must("Seed", http.MethodPut, certificate, map[string]any{"category": nil, "required": true, "default_channels": []string{"email", "inbox"},
		"lane": "system", "inbox": text("Sertifikan hazır", "", "/me/certificates"), "sample_variables": map[string]any{"Event": "x"}})
	e.refused(fiber.StatusUnprocessableEntity, "notification_type.required_email_locked", "Ada", http.MethodPatch, certificate,
		map[string]any{"revision": 2, "default_channels": []string{"inbox"}})
	off := e.must("Ada", http.MethodPatch, certificate, map[string]any{"revision": 2, "default_channels": []string{"email"}})
	if off.Inbox == nil || off.Inbox.Title != "Sertifikan hazır" || !slices.Equal(off.DefaultChannels, []string{"email"}) {
		t.Fatalf("inbox off: %s", off.raw)
	}
	if s := w.post(bearer(t, coreService, true, coreRoles...), "off", notification(certificate, recipient(personAyse, ""))); s.status != fiber.StatusCreated ||
		w.count(`SELECT count(*) FROM inbox_items`) != 0 {
		t.Errorf("a type whose inbox is off: %d %s", s.status, s.raw)
	}
	on := e.must("Ada", http.MethodPatch, certificate, map[string]any{"revision": 3, "default_channels": []string{"email", "inbox"}})
	if on.Inbox == nil || on.Inbox.Title != "Sertifikan hazır" {
		t.Errorf("inbox on again: %s", on.raw)
	}
}

func TestOfTwoChangesFromOneRevisionTheSecondIsRefused(t *testing.T) {
	w := newNotificationWorld(t)
	e := newTypeEditor(t, w, "skynotify:templates:read", "skynotify:templates:write")
	e.must("Seed", http.MethodPut, cancelled, cancelledSeed())
	answers := make([]typeAnswer, 2)
	var wait sync.WaitGroup
	for i, title := range []string{"Bir", "İki"} {
		wait.Add(1)
		go func() {
			defer wait.Done()
			answers[i] = e.do("Ada", http.MethodPatch, cancelled, map[string]any{"revision": 2, "inbox": text(title, "", "")})
		}()
	}
	wait.Wait()
	first, second := answers[0], answers[1]
	if first.status != fiber.StatusOK {
		first, second = second, first
	}
	if first.status != fiber.StatusOK || second.status != fiber.StatusConflict || second.Problem.Code != "notification_type.revision_conflict" ||
		second.Params["revision"] != float64(3) {
		t.Fatalf("answers: %d %s / %d %s", first.status, first.raw, second.status, second.raw)
	}
	if now := e.must("Okur", http.MethodGet, cancelled, nil); now.Revision != 3 || now.Inbox.Title != first.Inbox.Title {
		t.Errorf("now: %s", now.raw)
	}
}

func TestAnInboxTextIsPreviewedWithoutBeingWritten(t *testing.T) {
	w := newNotificationWorld(t)
	e := newTypeEditor(t, w, "skynotify:templates:read", "skynotify:templates:write")
	e.must("Seed", http.MethodPut, cancelled, cancelledSeed())
	for _, c := range []struct {
		body map[string]any
		want string
	}{
		{map[string]any{}, `{"title":"Kodlama Gecesi iptal","summary":"","link":"/events/evt-1"}`},
		{map[string]any{"variables": map[string]any{"EventName": "Bahar Şenliği", "EventId": "7"}}, `{"title":"Bahar Şenliği iptal","summary":"","link":"/events/7"}`},
		{map[string]any{"inbox": text("Dikkat: {{.EventName}}", "", "")}, `{"title":"Dikkat: Kodlama Gecesi","summary":"","link":""}`},
	} {
		if a := e.must("Okur", http.MethodPost, cancelled+"/inbox/preview", c.body); a.raw != c.want {
			t.Errorf("preview %v = %s, want %s", c.body, a.raw, c.want)
		}
	}
	bad := e.refused(fiber.StatusUnprocessableEntity, "notification_type.inbox_variant_invalid", "Okur", http.MethodPost, cancelled+"/inbox/preview",
		map[string]any{"inbox": text("{{.Nope}}", "{{.EventName", "https://evil.example/")})
	for _, problem := range []string{`{"field":"title","code":"unknown_variable","name":"Nope"}`, `{"field":"summary","code":"syntax"}`, `{"field":"link","code":"link_not_allowed"}`} {
		if !strings.Contains(bad.raw, problem) {
			t.Errorf("preview says %s, want %s", bad.raw, problem)
		}
	}
	e.refused(fiber.StatusBadRequest, "notification_type.inbox_variant_required", "Okur", http.MethodPost, "event.orphan/inbox/preview", map[string]any{})
	if now := e.must("Okur", http.MethodGet, cancelled, nil); now.Revision != 2 {
		t.Errorf("a preview wrote: %s", now.raw)
	}
}

func TestReadingTemplatesDoesNotChangeANotificationType(t *testing.T) {
	w := newNotificationWorld(t)
	reader := newTypeEditor(t, w, "skynotify:templates:read")
	if revisions := reader.revisions(cancelled); len(revisions) != 0 {
		t.Errorf("revisions of a type written by SQL: %+v", revisions)
	}
	reader.must("Okur", http.MethodPost, cancelled+"/inbox/preview", map[string]any{"inbox": text("x", "", "")})
	reader.refused(fiber.StatusForbidden, "server.forbidden", "Okur", http.MethodPatch, cancelled, map[string]any{"revision": 1})
	reader.refused(fiber.StatusForbidden, "server.forbidden", "Okur", http.MethodPost, cancelled+"/revisions/1/restore", map[string]any{"revision": 1})
}

// A type goes by e-mail only with a template to send: without one every
// notification of it would be refused, its inbox item with it.
func TestEmailIsAddedOnlyWithATemplate(t *testing.T) {
	w := newNotificationWorld(t)
	e := newTypeEditor(t, w, "skynotify:templates:read", "skynotify:templates:write")
	const linked = "core.linked"
	e.must("Seed", http.MethodPut, linked, map[string]any{"category": nil, "required": true, "default_channels": []string{"inbox"}, "lane": "system",
		"inbox": text("Eklendi", "", ""), "sample_variables": map[string]any{"Count": 2}})
	both := map[string]any{"revision": 1, "default_channels": []string{"email", "inbox"}}
	e.refused(fiber.StatusUnprocessableEntity, "notification_type.email_template_missing", "Ada", http.MethodPatch, linked, both)

	e.must("Seed", http.MethodPut, cancelled, cancelledSeed())
	e.must("Ada", http.MethodPatch, cancelled, map[string]any{"revision": 2, "default_channels": []string{"inbox"}})
	archive := func(at string) {
		t.Helper()
		if _, err := w.store.Conn.Exec(t.Context(), `UPDATE templates SET archived_at = `+at+` WHERE key = $1`, cancelled); err != nil {
			t.Fatal(err)
		}
	}
	archive("now()")
	e.refused(fiber.StatusUnprocessableEntity, "notification_type.email_template_missing", "Ada", http.MethodPatch, cancelled,
		map[string]any{"revision": 3, "default_channels": []string{"email"}})
	e.refused(fiber.StatusUnprocessableEntity, "notification_type.email_template_missing", "Ada", http.MethodPost, cancelled+"/revisions/2/restore",
		map[string]any{"revision": 3})
	if now := e.must("Okur", http.MethodGet, cancelled, nil); now.Revision != 3 || !slices.Equal(now.DefaultChannels, []string{"inbox"}) {
		t.Errorf("a refused change wrote: %s", now.raw)
	}
	archive("NULL")
	if got := e.must("Ada", http.MethodPost, cancelled+"/revisions/2/restore", map[string]any{"revision": 3}); !slices.Equal(got.DefaultChannels, []string{"email", "inbox"}) {
		t.Errorf("restored: %s", got.raw)
	}
}

// An inbox text ranges over a list it was given, once, and nothing it says
// can run or grow past that.
func TestAnInboxTextCannotRunAway(t *testing.T) {
	w := newNotificationWorld(t)
	e := newTypeEditor(t, w, "skynotify:templates:read", "skynotify:templates:write")
	seed := cancelledSeed()
	seed["sample_variables"] = map[string]any{"EventName": "Gece", "EventId": "evt-1", "Count": 1000000000,
		"Items": []any{map[string]any{"Title": "Bir"}, map[string]any{"Title": "İki"}}}
	e.must("Seed", http.MethodPut, cancelled, seed)
	preview := cancelled + "/inbox/preview"
	refused := func(method, path, summary, problem string) {
		t.Helper()
		if a := e.refused(fiber.StatusUnprocessableEntity, "notification_type.inbox_variant_invalid", "Ada", method, path,
			map[string]any{"revision": 2, "inbox": text("x", summary, "")}); !strings.Contains(a.raw, problem) {
			t.Errorf("%s: %s, want %s", summary, a.raw, problem)
		}
	}
	notAllowed := func(name string) string { return `{"field":"summary","code":"not_allowed","name":"` + name + `"}` }
	for summary, problem := range map[string]string{
		`{{range 1000000000}}{{end}}`:                               notAllowed("range"),
		`{{range $i := 1000000000}}{{end}}`:                         notAllowed("range"),
		`{{$n := 1000000000}}{{range $n}}{{end}}`:                   notAllowed("range"),
		`{{with 1000000000}}{{range .}}{{end}}{{end}}`:              notAllowed("range"),
		`{{range len .EventName}}{{end}}`:                           notAllowed("range"),
		`{{range .Items}}{{range $.Items}}{{end}}{{end}}`:           notAllowed("range"),
		`{{if .Items}}{{else}}{{range (len .Items)}}{{end}}{{end}}`: notAllowed("range"),
		`{{range .Count}}{{end}}`:                                   `{"field":"summary","code":"render"}`,
		`{{define "a"}}a{{end}}`:                                    notAllowed("define"),
		`{{define "a"}}{{template "a"}}{{end}}{{template "a"}}`:     notAllowed("define"),
		`{{block "a" .}}a{{end}}`:                                   notAllowed("define"),
		`{{template "summary" .}}`:                                  notAllowed("template"),
		`{{$x := "aa"}}{{$x = print $x $x}}{{$x}}`:                  notAllowed("print"),
		`{{printf "%1000000000d" 1}}`:                               notAllowed("printf"),
		`{{if (html .EventName)}}x{{end}}`:                          notAllowed("html"),
		`{{range .Items}}` + strings.Repeat("a", 900) + `{{end}}`:   `{"field":"summary","code":"too_long"}`,
	} {
		refused(http.MethodPatch, cancelled, summary, problem)
		refused(http.MethodPost, preview, summary, problem)
	}
	// Without a sample to render with, what runs away is refused all the same.
	if a := e.refused(fiber.StatusUnprocessableEntity, "notification_type.inbox_variant_invalid", "Ada", http.MethodPatch, "event.orphan",
		map[string]any{"revision": 1, "inbox": text("x", `{{range 1000000000}}{{end}}`, "")}); !strings.Contains(a.raw, notAllowed("range")) {
		t.Errorf("no sample: %s", a.raw)
	}

	// The output stops at its limit, however long the list.
	long := make([]int, 2000)
	if a := e.refused(fiber.StatusUnprocessableEntity, "notification_type.inbox_variant_invalid", "Ada", http.MethodPost, preview, map[string]any{
		"inbox": text("x", `{{range .Items}}`+strings.Repeat("a", 3000)+`{{end}}`, ""), "variables": map[string]any{"Items": long}}); !strings.Contains(a.raw, `"too_long"`) {
		t.Errorf("a long list: %s", a.raw)
	}
	if a := e.refused(fiber.StatusBadRequest, "validation.error", "Ada", http.MethodPost, preview, map[string]any{
		"variables": map[string]any{"EventName": strings.Repeat("a", 64<<10)}}); !strings.Contains(a.raw, `"field":"variables","code":"max_length"`) {
		t.Errorf("too many variables: %s", a.raw)
	}

	titles := `{{range $i, $item := .Items}}{{if $i}}, {{end}}{{$item.Title}}{{end}}{{range $.Items}} {{.Title}}{{end}}`
	if a := e.must("Okur", http.MethodPost, preview, map[string]any{"inbox": text("x", titles, "")}); a.raw != `{"title":"x","summary":"Bir, İki Bir İki","link":""}` {
		t.Errorf("a list: %s", a.raw)
	}
	e.must("Ada", http.MethodPatch, cancelled, map[string]any{"revision": 2, "inbox": text("x", titles, "")})
}

// The seed's text is held to the same rule, and the shapes the repo's texts
// are written in all pass it.
func TestTheSeedsInboxTextCannotRunAwayEither(t *testing.T) {
	w := newNotificationWorld(t)
	e := newTypeEditor(t, w, "skynotify:templates:read", "skynotify:templates:write")
	put := func(title, summary, link string) typeAnswer {
		seed := cancelledSeed()
		seed["inbox"] = text(title, summary, link)
		return e.do("Seed", http.MethodPut, cancelled, seed)
	}
	for _, c := range []struct{ title, summary, link, part, name string }{
		{`{{define "a"}}a{{end}}x`, "", "", "title", "define"},
		{"x", `{{range 1000000000}}{{end}}`, "", "summary", "range"},
		{"x", `{{range .Items}}{{range $.Items}}{{end}}{{end}}`, "", "summary", "range"},
		{"x", "", `/{{printf "%1000000000d" 1}}`, "link", "printf"},
	} {
		if a := put(c.title, c.summary, c.link); a.status != fiber.StatusBadRequest || a.Problem.Code != "notification_type.inbox_variant_invalid" ||
			a.Params["part"] != c.part || a.Params["name"] != c.name {
			t.Errorf("%+v: %d %s", c, a.status, a.raw)
		}
	}
	for _, summary := range []string{
		"{{range $i, $item := .Items}}{{if $i}}, {{end}}{{$item.Title}}{{end}}",
		"{{range $i, $s := .Sessions}}{{if $i}}, {{end}}{{$s.Title}}{{end}}",
		"{{if .StartsAt}}{{.StartsAt}}{{if .Venue}} · {{end}}{{end}}{{.Venue}}",
		"{{if .CancelReason}}{{.CancelReason}}{{else}}{{.EventStart}}{{end}}",
		"{{.TeamName}} {{if eq .Action `added`}}{{if eq .Role `leader`}}lider{{else if eq .Role `coordinator`}}koordinatör{{else}}eklendin{{end}}{{else}}çıkarıldın{{end}}",
		"{{if not .TeamName}}{{.OwnerTeam}}{{end}}",
	} {
		if a := put("{{.EventName}}", summary, "https://admin.yildizskylab.com/groups{{if .GroupId}}/{{.GroupId}}{{end}}"); a.status != fiber.StatusOK {
			t.Errorf("%s: %d %s", summary, a.status, a.raw)
		}
	}
}

// The text a closed inbox keeps is the operator's as much as an open one's.
func TestTheSeedDoesNotDropAClosedInboxsText(t *testing.T) {
	w := newNotificationWorld(t)
	e := newTypeEditor(t, w, "skynotify:templates:read", "skynotify:templates:write")
	closed := cancelledSeed()
	closed["default_channels"] = []string{"email"}
	delete(closed, "inbox")

	// The seed takes the operator's closing in: the text that goes is its own.
	e.must("Seed", http.MethodPut, cancelled, cancelledSeed())
	e.must("Ada", http.MethodPatch, cancelled, map[string]any{"revision": 2, "default_channels": []string{"email"}})
	if got := e.must("Seed", http.MethodPut, cancelled, closed); got.Revision != 4 || got.Inbox != nil || got.OperatorChangedAt != nil {
		t.Fatalf("the seed closed it too: %s", got.raw)
	}

	e.must("Ada", http.MethodPatch, cancelled, map[string]any{"revision": 4, "inbox": text("Taslak: {{.EventName}}", "", "/events/{{.EventId}}")})
	if conflict := e.refused(fiber.StatusConflict, "notification_type.seed_conflict", "Seed", http.MethodPut, cancelled, closed); !strings.Contains(conflict.raw, `"fields":["inbox.title","inbox.link"]`) {
		t.Errorf("conflict: %s", conflict.raw)
	}
	if now := e.must("Okur", http.MethodGet, cancelled, nil); now.Revision != 5 || now.Inbox == nil || now.Inbox.Title != "Taslak: {{.EventName}}" {
		t.Errorf("the text went: %s", now.raw)
	}
}
