package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/news"
)

// Scheduled News sends (docs/zamanlanmis-gonderim.md), through the routes and
// the runner production uses. Time passes by moving a send's own times back.

const scheduleNewsPath = "/v1/news_sends/scheduled"

type newsScheduleWorld struct {
	*newsWorld
	kc    *scheduleKeycloak
	token string
}

func newNewsScheduleWorld(t *testing.T, with ...func(*handlers.NewsSendOptions)) *newsScheduleWorld {
	t.Helper()
	with = append([]func(*handlers.NewsSendOptions){func(o *handlers.NewsSendOptions) { o.Schedule = true }}, with...)
	w := &newsScheduleWorld{newsWorld: newNewsWorld(t, true, with...), token: bearer(t, yusuf.sub, false, announcerRoles...)}
	w.kc = &scheduleKeycloak{approverDirectory: &approverDirectory{}, disabled: map[string]bool{}, gone: map[string]bool{},
		roles: map[string][]string{yusuf.sub: announcerRoles}}
	if _, err := w.store.PublishTemplateWrite(context.Background(), database.VersionAuthor{Kind: database.TemplateAuthorKindTemplateSeed},
		func(q *database.Queries) (database.Template, error) {
			return q.UpsertTemplateByKey(context.Background(), database.UpsertTemplateByKeyParams{
				Key: news.TemplateKey, Name: "Haber ve duyuru", Subject: "{{.Subject}}",
				HtmlContent:      `<p>{{.AudienceReason}} · {{.CategoryLabel}}</p>{{if .FullBody}}{{safeHTML .BodyHtml}}{{end}}<a href="{{.ReadMoreUrl}}">Devamı</a><a href="{{.UnsubscribeUrl}}">Abonelikten çık</a>`,
				PlainTextContent: "{{.Title}} {{.UnsubscribeUrl}}", ReactEmailContent: "{}", ContractRequiredVariables: []byte(`[{"name": "Subject", "reason": null}]`),
			})
		}); err != nil {
		t.Fatal(err)
	}
	return w
}

// runner is a SkyNotify process that fires.
func (w *newsScheduleWorld) runner() *handlers.ScheduleRunner {
	return handlers.NewScheduleRunner(w.store, w.mail, w.kc, w.sends, "skynotify", "https://notify.example.org/")
}

func (w *newsScheduleWorld) fire() int {
	w.t.Helper()
	fired, err := w.runner().FireDue(context.Background())
	if err != nil {
		w.t.Fatal(err)
	}
	return fired
}

func (w *newsScheduleWorld) schedule(send map[string]any) uuid.UUID {
	w.t.Helper()
	send = maps.Clone(send)
	send["scheduled_at"] = at(11 * time.Minute)
	s := w.postTo(scheduleNewsPath, w.token, send)
	if s.status != fiber.StatusCreated || s.result.Queued != 0 {
		w.t.Fatalf("schedule: %d %s", s.status, s.raw)
	}
	return s.result.ID
}

func (w *newsScheduleWorld) elapse(task uuid.UUID, d time.Duration) {
	w.t.Helper()
	w.exec(`UPDATE mail_tasks SET scheduled_at = scheduled_at - make_interval(secs => $2),
	            schedule_due_at = schedule_due_at - make_interval(secs => $2) WHERE id = $1`, task, d.Seconds())
}

func (w *newsScheduleWorld) patch(task uuid.UUID, body map[string]any) (int, string) {
	w.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		w.t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPatch, "/v1/mail_tasks/"+task.String()+"/schedule", bytes.NewReader(raw))
	request.Header.Set("Authorization", "Bearer "+w.token)
	request.Header.Set("Content-Type", "application/json")
	response, err := w.app.Test(request, fiber.TestConfig{Timeout: 30 * time.Second})
	if err != nil {
		w.t.Fatal(err)
	}
	answer, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(answer)
}

type newsPage struct {
	scheduledSend
	Source *handlers.SendSource `json:"source"`
}

func (w *newsScheduleWorld) page(task uuid.UUID) newsPage {
	w.t.Helper()
	var page newsPage
	if status, _ := w.get("/v1/mail_tasks/"+task.String(), bearer(w.t, yk, false, "skynotify:access", "skynotify:mails:read"), &page); status != fiber.StatusOK || page.Source == nil || page.Schedule == nil {
		w.t.Fatalf("the send's page = %d, source %v, schedule %v", status, page.Source, page.Schedule)
	}
	return page
}

// A record goes out as it was when it was scheduled, to who the audience has
// when it fires, once: the send holds the audience from the start, and
// whoever got the record by another send is left out.
func TestAScheduledNewsSendGoesOutAsItWasScheduled(t *testing.T) {
	w := newNewsScheduleWorld(t, func(o *handlers.NewsSendOptions) { o.Inbox, o.InboxMetrics = true, &handlers.InboxMetrics{} })
	send := newsSend("kayitlar", "members")
	send["channels"] = []string{"email", "inbox"}
	task := w.schedule(send)
	if n := w.count(`SELECT count(*) FROM mail_queue`) + w.count(`SELECT count(*) FROM inbox_items`); n != 0 {
		t.Fatalf("%d rows and items before its time", n)
	}
	if w.page(task).Source.Changed {
		t.Error("changed before the record is edited")
	}
	for path, body := range map[string]map[string]any{"/v1/news_sends": send, scheduleNewsPath: with(send, map[string]any{"scheduled_at": at(time.Hour)})} {
		if s := w.postTo(path, w.token, body); s.status != fiber.StatusConflict || s.error.Code != "news_send.already_scheduled" || s.error.Params["task_id"] != task.String() {
			t.Errorf("%s while one waits = %d %s", path, s.status, s.raw)
		}
	}
	// The same record goes to a team at once; then someone joins.
	team := w.postTo("/v1/news_sends", w.token, with(newsSend("kayitlar", "teams", "/UYELER/ARGE/WEBLAB"), map[string]any{"channels": []string{"email", "inbox"}}))
	if team.status != fiber.StatusCreated || team.result.Queued != 2 {
		t.Fatalf("the team's send: %d %s", team.status, team.raw)
	}
	w.joins(newMember("71"))
	w.edit("kayitlar", func(r *news.Record) { r.Version, r.Title = 4, "Kayıtlar uzatıldı" })
	if page := w.page(task); !page.Source.Changed || page.Source.Version != 3 || page.Status != "scheduled" {
		t.Errorf("after the record's edit: %+v %s", page.Source, page.Status)
	}

	if n := w.fire(); n != 0 {
		t.Fatalf("%d fired before its time", n)
	}
	w.elapse(task, 12*time.Minute)
	fired := make(chan int, 2)
	for range 2 {
		go func() {
			n, err := w.runner().FireDue(context.Background())
			if err != nil {
				t.Error(err)
			}
			fired <- n
		}()
	}
	if n := <-fired + <-fired; n != 1 {
		t.Fatalf("two processes fired it %d times", n)
	}
	w.elapse(task, time.Hour)
	if n := w.fire(); n != 0 {
		t.Errorf("fired again")
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1`, task); n != 2 {
		t.Errorf("%d rows, want Zeynep and who joined", n)
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1 AND subject = 'Duyuru: Kayıtlar açıldı' AND source_ref = 'news:kayitlar'
		AND list_unsubscribe_url LIKE 'https://core.example/%' AND body_html LIKE '%SKY LAB üyesi olduğun için%'`, task); n != 2 {
		t.Errorf("%d of 2 rows carry the record as it was scheduled, core's link and reason", n)
	}
	w.nobodyTwice()
	items := w.newsItems()
	if len(items) != 5 {
		t.Errorf("items of %v, want 5 people", items)
	}
	for person, n := range items {
		if n != 1 {
			t.Errorf("%s has %d items", person, n)
		}
	}
	page := w.page(task)
	if page.Schedule.State != "fired" || page.Source.Version != 3 || !page.Source.Changed {
		t.Errorf("after it went out: %+v %+v", page.Schedule, page.Source)
	}
	if n := w.count(`SELECT count(*) FROM mail_tasks WHERE id = $1 AND (source_counts -> 'already_received')::int = 2`, task); n != 1 {
		t.Error("the send does not say how many already had the record")
	}
	if s := w.post(w.token, send); s.status != fiber.StatusConflict || s.error.Code != "news_send.already_sent" {
		t.Errorf("the record again: %d %s", s.status, s.raw)
	}
}

// What stops a send at its time, what is tried again, and that a send given
// up holds the record back no longer.
func TestAScheduledNewsSendThatCannotGoOut(t *testing.T) {
	const team = "/UYELER/ARGE/WEBLAB"
	restore := func(w *newsScheduleWorld) {
		w.cms.mu.Lock()
		w.cms.down = false
		w.cms.mu.Unlock()
		w.audiences.mu.Lock()
		w.audiences.err = nil
		w.audiences.mu.Unlock()
	}
	for name, tc := range map[string]struct {
		code   string
		final  bool
		break_ func(w *newsScheduleWorld)
	}{
		"archived": {"record_archived", true, func(w *newsScheduleWorld) {
			w.cms.mu.Lock()
			delete(w.cms.records, "kayitlar")
			w.cms.mu.Unlock()
		}},
		"no longer public": {"record_archived", true, func(w *newsScheduleWorld) {
			w.edit("kayitlar", func(r *news.Record) { r.Audience = news.AudienceTeams })
		}},
		"the team is gone": {"audience_unavailable", true, func(w *newsScheduleWorld) { w.audiences.err = news.ErrTeamUnknown }},
		"nobody is left": {"audience_empty", true, func(w *newsScheduleWorld) {
			w.audience("teams:"+team, func([]news.Person) []news.Person { return nil })
		}},
		"the sender may no longer send": {"sender_not_allowed", true, func(w *newsScheduleWorld) {
			w.kc.set(func(k *scheduleKeycloak) { k.roles[yusuf.sub] = []string{"skynotify:access", "skynotify:mails:write"} })
		}},
		"switched off": {"not_enabled", true, func(w *newsScheduleWorld) {
			w.sends = handlers.NewNewsSendHandler(w.store, w.mail, w.cms, w.audiences, handlers.NewsSendOptions{})
		}},
		"the CMS is down":      {"record_unavailable", false, func(w *newsScheduleWorld) { w.cms.down = true }},
		"core does not answer": {"preference_unavailable", false, func(w *newsScheduleWorld) { w.audiences.err = errKeycloakDown }},
	} {
		t.Run(name, func(t *testing.T) {
			w := newNewsScheduleWorld(t)
			task := w.schedule(newsSend("kayitlar", "teams", team))
			w.elapse(task, 12*time.Minute)
			tc.break_(w)
			if n := w.fire(); n != 0 {
				t.Fatalf("%d fired", n)
			}
			page := w.page(task)
			want := map[bool]string{true: "fire_failed", false: "scheduled"}[tc.final]
			if page.error() != tc.code || page.Schedule.State != want {
				t.Fatalf("%s %q, want %s %q", page.Schedule.State, page.error(), want, tc.code)
			}
			if n := w.count(`SELECT count(*) FROM mail_queue WHERE source_ref IS NOT NULL`); n != 0 {
				t.Errorf("%d rows were written", n)
			}
			restore(w)
			if tc.final {
				// Given up, it holds the record back no longer.
				if n := w.count(`SELECT count(*) FROM mail_tasks WHERE id = $1 AND cancelled_at IS NULL`, task); n != 1 {
					t.Error("it reads as cancelled")
				}
				if name == "the sender may no longer send" || name == "the team is gone" {
					if s := w.post(w.token, newsSend("kayitlar", "teams", team)); s.status != fiber.StatusCreated {
						t.Errorf("the record sent by hand after: %d %s", s.status, s.raw)
					}
				}
				return
			}
			w.elapse(task, 2*time.Minute)
			if n := w.fire(); n != 1 {
				t.Errorf("the next attempt fired %d", n)
			}
		})
	}
}

// An edit keeps the version unless refresh_source asks for the one now; what
// the sender wrote stays.
func TestAScheduledNewsSendIsEdited(t *testing.T) {
	w := newNewsScheduleWorld(t, func(o *handlers.NewsSendOptions) { o.Inbox, o.InboxMetrics = true, &handlers.InboxMetrics{} })
	send := newsSend("kayitlar", "members")
	send["channels"], send["preheader"] = []string{"email", "inbox"}, "Benim önizlemem"
	task := w.schedule(send)
	w.edit("kayitlar", func(r *news.Record) { r.Version, r.Title, r.Summary = 4, "Kayıtlar uzatıldı", "Son hafta" })

	holds := func(version int, subject, preheader, title, summary string) {
		t.Helper()
		if n := w.count(`SELECT count(*) FROM mail_tasks WHERE id = $1 AND source_version = $2 AND body_variables ->> 'Subject' = $3
			AND body_variables ->> 'Preheader' = $4 AND inbox ->> 'title' = $5 AND inbox ->> 'summary' = $6`,
			task, version, subject, preheader, title, summary); n != 1 {
			t.Errorf("the send does not hold v%d %q %q %q %q", version, subject, preheader, title, summary)
		}
	}
	for _, body := range []map[string]any{{"body_variables": map[string]any{"Subject": "x"}}, {"format": "html"}} {
		if status, raw := w.patch(task, body); status != fiber.StatusBadRequest {
			t.Errorf("PATCH %v = %d %s", body, status, raw)
		}
	}
	if status, raw := w.patch(task, map[string]any{"format": "summary"}); status != fiber.StatusOK {
		t.Fatalf("PATCH the format = %d %s", status, raw)
	}
	holds(3, "Duyuru: Kayıtlar açıldı", "Benim önizlemem", "Kayıtlar açıldı", "Bahar dönemi")
	if status, raw := w.patch(task, map[string]any{"refresh_source": true}); status != fiber.StatusOK {
		t.Fatalf("PATCH refresh_source = %d %s", status, raw)
	}
	holds(4, "Duyuru: Kayıtlar uzatıldı", "Benim önizlemem", "Kayıtlar uzatıldı", "Son hafta")
	if page := w.page(task); page.Source.Version != 4 || page.Source.Changed {
		t.Errorf("after the refresh: %+v", page.Source)
	}
	if status, raw := w.patch(task, map[string]any{"subject": "Kendi konum", "preheader": ""}); status != fiber.StatusOK {
		t.Fatalf("PATCH the subject = %d %s", status, raw)
	}
	holds(4, "Kendi konum", "Son hafta", "Kayıtlar uzatıldı", "Son hafta")

	w.edit("kayitlar", func(r *news.Record) { r.Kind = news.KindNews })
	if status, raw := w.patch(task, map[string]any{"refresh_source": true}); status != fiber.StatusConflict || !strings.Contains(raw, "news_send.kind_changed") {
		t.Errorf("PATCH refresh_source after its kind changed = %d %s", status, raw)
	}
	w.elapse(task, 12*time.Minute)
	if n := w.fire(); n != 1 {
		t.Fatalf("%d fired", n)
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1 AND subject = 'Kendi konum' AND body_html NOT LIKE '%gelme%'`, task); n != 3 {
		t.Errorf("%d of 3 rows carry the edit", n)
	}
	if status, _ := w.patch(task, map[string]any{"subject": "Geç"}); status != fiber.StatusConflict {
		t.Errorf("PATCH after it went out = %d", status)
	}
}

// Cancelled before its time it never goes out, and the record can be
// scheduled again; who may not send News cannot schedule one.
func TestAScheduledNewsSendIsCancelled(t *testing.T) {
	w := newNewsScheduleWorld(t)
	send := with(newsSend("kayitlar", "members"), map[string]any{"scheduled_at": at(time.Hour)})
	for name, roles := range map[string][]string{"without the news role": {"skynotify:access", "skynotify:mails:write"}, "without a role": {"skynotify:access"}} {
		if s := w.postTo(scheduleNewsPath, bearer(t, yk, false, roles...), send); s.status != fiber.StatusForbidden {
			t.Errorf("%s: %d %s", name, s.status, s.raw)
		}
	}
	if s := w.postTo(scheduleNewsPath, w.token, with(send, map[string]any{"scheduled_at": at(time.Minute)})); s.status != fiber.StatusBadRequest || s.error.Code != "schedule.too_soon" {
		t.Errorf("a time too near: %d %s", s.status, s.raw)
	}
	if s := w.postTo(scheduleNewsPath, w.token, newsSend("kayitlar", "members")); s.status != fiber.StatusBadRequest {
		t.Errorf("without a time: %d %s", s.status, s.raw)
	}
	if n := w.count(`SELECT count(*) FROM mail_tasks`); n != 0 {
		t.Fatalf("%d sends were written by refused requests", n)
	}
	task := w.schedule(newsSend("kayitlar", "members"))
	if s := w.postTo("/v1/mail_tasks/"+task.String()+"/cancel", w.token, nil); s.status != fiber.StatusOK {
		t.Fatalf("cancel: %d %s", s.status, s.raw)
	}
	w.elapse(task, 12*time.Minute)
	if n := w.fire(); n != 0 {
		t.Fatal("a cancelled send went out")
	}
	w.schedule(newsSend("kayitlar", "members"))
}

// core approves a newer version for the audience of a send that waits: the send
// keeps its time and goes out with that version, once; the one it was scheduled
// with never does. Approving it again, or an older one late, changes nothing.
func TestTheVersionApprovedInCoreTakesTheScheduledSendsPlace(t *testing.T) {
	w := newNewsScheduleWorld(t, func(o *handlers.NewsSendOptions) { o.Inbox, o.InboxMetrics = true, &handlers.InboxMetrics{} })
	core := bearer(t, newsService, true, newsServiceRoles...)
	send := newsSend("kayitlar", "members")
	send["channels"] = []string{"email", "inbox"}
	task := w.schedule(send)
	when := w.page(task).Schedule.ScheduledAt
	w.edit("kayitlar", func(r *news.Record) { r.Version, r.Title = 4, "Kayıtlar uzatıldı" })

	holds := func(step string, s approvedSent) {
		t.Helper()
		if s.status != fiber.StatusCreated || s.result.ID != task || s.result.Queued != 0 || s.result.Status != "scheduled" ||
			s.result.ScheduledAt == nil || !s.result.ScheduledAt.Equal(when) || s.result.Source.Version != 4 {
			t.Fatalf("%s: %d %s", step, s.status, s.raw)
		}
		if page := w.page(task); page.Source.Version != 4 || page.Source.Changed || page.Schedule.State != "scheduled" || !page.Schedule.ScheduledAt.Equal(when) {
			t.Errorf("%s: %+v %+v", step, page.Schedule, page.Source)
		}
		if n := w.count(`SELECT count(*) FROM mail_task_events WHERE task_id = $1 AND kind = 'rescheduled' AND actor_sub = $2`, task, approver); n != 1 {
			t.Errorf("%s: the history says it %d times, want once", step, n)
		}
	}
	holds("approved", w.approve(core, "news:1:v4:a", approvedSend("kayitlar", 4, "members")))
	if s := w.approve(core, "news:1:v4:a", approvedSend("kayitlar", 4, "members")); s.replayed != "true" {
		t.Errorf("the same key: %d %q %s", s.status, s.replayed, s.raw)
	}
	holds("approved again", w.approve(core, "news:1:v4:b", approvedSend("kayitlar", 4, "members")))
	holds("an older version late", w.approve(core, "news:1:v3:a", approvedSend("kayitlar", 3, "members")))
	if status, report, raw := w.report(core, task.String()); status != fiber.StatusOK || report.Approval == nil || report.Approval.ApprovedBy != approver || report.Approval.ExpectedVersion != 4 {
		t.Errorf("core reads the send: %d %s", status, raw)
	}
	if n := w.count(`SELECT count(*) FROM mail_tasks`); n != 1 {
		t.Errorf("%d sends, want the one", n)
	}

	w.elapse(task, 12*time.Minute)
	if n := w.fire(); n != 1 {
		t.Fatalf("%d fired", n)
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1 AND subject = 'Duyuru: Kayıtlar uzatıldı'`, task); n != 3 || w.count(`SELECT count(*) FROM mail_queue`) != 3 {
		t.Errorf("%d of 3 mails carry the approved version", n)
	}
	if n := w.count(`SELECT count(*) FROM inbox_items WHERE title <> 'Kayıtlar uzatıldı'`); n != 0 || len(w.newsItems()) == 0 {
		t.Errorf("%d inbox items carry the version before", n)
	}
	w.nobodyTwice()
	w.edit("kayitlar", func(r *news.Record) { r.Version = 5 })
	if s := w.approve(core, "news:1:v5:a", approvedSend("kayitlar", 5, "members")); s.status != fiber.StatusConflict || s.error.Code != "news_send.already_sent" || s.error.Params["task_id"] != task.String() {
		t.Errorf("a version approved after it went out: %d %s", s.status, s.raw)
	}
}

// The first approval of the version a send was scheduled with takes its
// sender's own subject away: what was approved goes. One approved while it goes out waits for the outcome.
func TestAnApprovalOfAScheduledSendsOwnVersion(t *testing.T) {
	w := newNewsScheduleWorld(t)
	core := bearer(t, newsService, true, newsServiceRoles...)
	send := newsSend("kayitlar", "members")
	send["subject"] = "Benim konum"
	task := w.schedule(send)
	if s := w.approve(core, "news:1:v3:a", approvedSend("kayitlar", 3, "members")); s.status != fiber.StatusCreated || s.result.ID != task {
		t.Fatalf("approve: %d %s", s.status, s.raw)
	}
	holds := func(when string) {
		t.Helper()
		if n := w.count(`SELECT count(*) FROM mail_tasks WHERE id = $1 AND body_variables ->> 'Subject' = 'Duyuru: Kayıtlar açıldı' AND source_version = 3 AND channels @> '{email}'
			AND (SELECT count(*) FROM mail_task_events e WHERE e.task_id = $1 AND e.kind = 'rescheduled' AND e.actor_sub = $2) = 1`, task, approver); n != 1 {
			t.Errorf("%s: the send does not hold what was approved", when)
		}
		if status, report, raw := w.report(core, task.String()); status != fiber.StatusOK || report.Approval == nil || report.Approval.ApprovedBy != approver {
			t.Errorf("%s: core reads the send: %d %s", when, status, raw)
		}
	}
	holds("approved")

	w.edit("kayitlar", func(r *news.Record) { r.Version = 4 })
	w.exec(`UPDATE mail_tasks SET schedule_state = 'firing', schedule_claimed_by = 'another', schedule_claimed_at = now(), fire_attempts = 1 WHERE id = $1`, task)
	s := w.approve(core, "news:1:v4:a", approvedSend("kayitlar", 4, "members"))
	if s.status != fiber.StatusServiceUnavailable || s.error.Code != "news_send.schedule_firing" || s.retryAfter == "" || s.error.Params["task_id"] != task.String() {
		t.Errorf("while it goes out: %d %s, Retry-After %q", s.status, s.raw, s.retryAfter)
	}
	holds("going out")
}

// What core approved is what goes: only its time is changed from then on. The
// fields as they are, sent back with a new time, are no change.
func TestAnApprovedNewsSendsTextIsNotEdited(t *testing.T) {
	w := newNewsScheduleWorld(t)
	core := bearer(t, newsService, true, newsServiceRoles...)
	task := w.schedule(newsSend("kayitlar", "members"))
	if s := w.approve(core, "news:1:v3:a", with(approvedSend("kayitlar", 3, "members"), map[string]any{"subject": "Onaylanan konu"})); s.status != fiber.StatusCreated {
		t.Fatalf("approve: %d %s", s.status, s.raw)
	}
	stored := func() (text string) {
		t.Helper()
		if err := w.store.Conn.QueryRow(context.Background(), `SELECT concat(body_variables, source_version, source_snapshot, tracking_requested) FROM mail_tasks WHERE id = $1`, task).Scan(&text); err != nil {
			t.Fatal(err)
		}
		return text
	}
	approved, revision := stored(), w.page(task).Schedule.Revision
	w.edit("kayitlar", func(r *news.Record) { r.Version, r.Title = 4, "Kayıtlar uzatıldı" })
	untracked := w.count(`SELECT count(*) FROM mail_tasks WHERE id = $1 AND tracking_requested`, task) == 0
	for _, body := range []map[string]any{
		{"subject": "Başka"}, {"subject": ""}, {"preheader": "Başka"}, {"format": "summary"}, {"refresh_source": true}, {"tracking": untracked},
		{"scheduled_at": at(time.Hour), "subject": "Başka"},
	} {
		if status, raw := w.patch(task, body); status != fiber.StatusConflict || !strings.Contains(raw, "schedule.approved") {
			t.Errorf("PATCH %v = %d %s", body, status, raw)
		}
	}
	if page := w.page(task); stored() != approved || page.Schedule.Revision != revision {
		t.Fatalf("a refused edit changed the send: revision %d, %s", page.Schedule.Revision, stored())
	}

	later := at(time.Hour)
	for _, body := range []map[string]any{{"scheduled_at": later}, {"scheduled_at": later, "subject": "Onaylanan konu", "format": "full"}} {
		if status, raw := w.patch(task, body); status != fiber.StatusOK {
			t.Fatalf("PATCH %v = %d %s", body, status, raw)
		}
	}
	if stored() != approved {
		t.Errorf("a new time changed the text: %s", stored())
	}
	if status, report, raw := w.report(core, task.String()); status != fiber.StatusOK || report.Approval == nil || report.Approval.ApprovedBy != approver {
		t.Errorf("after a new time core reads: %d %s", status, raw)
	}
	w.elapse(task, 2*time.Hour)
	if n := w.fire(); n != 1 {
		t.Fatalf("%d fired", n)
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1 AND subject = 'Onaylanan konu'`, task); n != 3 {
		t.Errorf("%d of 3 mails carry the approved subject", n)
	}
}

// core approves a mail: a send scheduled to the inbox alone goes by e-mail too,
// of the version it was scheduled with or a newer one.
func TestAnApprovalOfASendToTheInboxAloneIsMailed(t *testing.T) {
	for _, version := range []int{3, 4} {
		t.Run(fmt.Sprint("version ", version), func(t *testing.T) {
			w := newNewsScheduleWorld(t, func(o *handlers.NewsSendOptions) { o.Inbox, o.InboxMetrics = true, &handlers.InboxMetrics{} })
			task := w.schedule(with(newsSend("kayitlar", "members"), map[string]any{"channels": []string{"inbox"}}))
			w.edit("kayitlar", func(r *news.Record) { r.Version = version })
			if s := w.approve(bearer(t, newsService, true, newsServiceRoles...), "news:1:a", approvedSend("kayitlar", version, "members")); s.status != fiber.StatusCreated || s.result.ID != task {
				t.Fatalf("approve: %d %s", s.status, s.raw)
			}
			w.elapse(task, 12*time.Minute)
			if n := w.fire(); n != 1 {
				t.Fatalf("%d fired", n)
			}
			if mails := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1`, task); mails != 3 || len(w.newsItems()) == 0 {
				t.Errorf("%d mails and %d inbox items, want 3 and some", mails, len(w.newsItems()))
			}
			w.nobodyTwice()
		})
	}
}

// An approved text the send's template version does not render is refused at the
// approval, and the send stays as it was.
func TestAnApprovedTextThatDoesNotRenderIsRefusedAtOnce(t *testing.T) {
	w := newNewsScheduleWorld(t)
	task := w.schedule(newsSend("kayitlar", "members"))
	w.exec(`UPDATE template_versions SET html_content = '{{index .Subject 9999}}' WHERE id = (SELECT template_version_id FROM mail_tasks WHERE id = $1)`, task)
	w.edit("kayitlar", func(r *news.Record) { r.Version = 4 })
	s := w.approve(bearer(t, newsService, true, newsServiceRoles...), "news:1:v4:a", approvedSend("kayitlar", 4, "members"))
	if s.status != fiber.StatusUnprocessableEntity || s.error.Code != "schedule.content_invalid" {
		t.Errorf("approve: %d %s", s.status, s.raw)
	}
	if page := w.page(task); page.Source.Version != 3 || page.Schedule.State != "scheduled" || w.count(`SELECT count(*) FROM news_send_approvals`) != 0 {
		t.Errorf("after the refusal: %+v %+v", page.Schedule, page.Source)
	}
}

// Off (SKYNOTIFY_NEWS_APPROVAL_SCHEDULE) no News send is scheduled.
func TestANewsSendTakesNoTimeWhileThatIsOff(t *testing.T) {
	w := newNewsScheduleWorld(t, func(o *handlers.NewsSendOptions) { o.Schedule = false })
	if s := w.postTo(scheduleNewsPath, w.token, with(newsSend("kayitlar", "members"), map[string]any{"scheduled_at": at(time.Hour)})); s.status != fiber.StatusConflict || s.error.Code != "schedule.not_supported" {
		t.Errorf("schedule: %d %s", s.status, s.raw)
	}
	if n := w.count(`SELECT count(*) FROM mail_tasks`); n != 0 {
		t.Errorf("%d sends", n)
	}
	var available handlers.NewsSendAvailability
	if status, raw := w.get("/v1/news_sends/availability", w.token, &available); status != fiber.StatusOK || !available.Available || available.ScheduleAvailable {
		t.Errorf("availability: %d %s", status, raw)
	}
}
