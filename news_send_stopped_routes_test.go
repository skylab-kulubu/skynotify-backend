package main

import (
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/news"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
)

// A News send's report says who stopped it and how many people that left out,
// to core's service account too; its status stays what it was without it.
func TestANewsSendsReportSaysThatItWasStopped(t *testing.T) {
	core := bearer(t, newsService, true, newsServiceRoles...)
	control := func(w *newsScheduleWorld, id uuid.UUID, action string) {
		t.Helper()
		if s := w.postTo("/v1/mail_tasks/"+id.String()+"/"+action, w.token, nil); s.status != fiber.StatusOK {
			t.Fatalf("%s: %d %s", action, s.status, s.raw)
		}
	}
	check := func(w *newsScheduleWorld, when string, id uuid.UUID, status handlers.SendStatus, stopped string, remaining int64) {
		t.Helper()
		code, report, raw := w.report(core, id.String())
		if code != fiber.StatusOK || report.Status != status {
			t.Fatalf("%s: %d %s, want status %s", when, code, raw, status)
		}
		if stopped == "" {
			if !strings.Contains(raw, `"stopped":null`) || !strings.Contains(raw, `"remaining":null`) {
				t.Errorf("%s: %s, want nobody to have stopped it", when, raw)
			}
			return
		}
		if report.Stopped == nil || *report.Stopped != stopped {
			t.Errorf("%s: %s, want %s", when, raw, stopped)
		}
		if (report.Remaining != nil) != (remaining >= 0) || report.Remaining != nil && *report.Remaining != remaining {
			t.Errorf("%s: %s, want %d remaining", when, raw, remaining)
		}
	}
	approved := func() (*newsScheduleWorld, uuid.UUID) {
		t.Helper()
		w := newNewsScheduleWorld(t)
		s := w.approve(core, "durum", with(newsSend("kayitlar", "members"), map[string]any{
			"expected_version": 3, "approved_in": "core", "approved_by": approver, "requested_by": submitter}))
		if s.status != fiber.StatusCreated || s.result.Queued != 3 {
			t.Fatalf("approve: %d %s", s.status, s.raw)
		}
		return w, s.result.ID
	}
	row := func(w *newsScheduleWorld, id uuid.UUID, email, set string) {
		t.Helper()
		w.exec(`UPDATE mail_queue SET `+set+` WHERE task_id = $1 AND recipient_email = $2`, id, email)
	}
	const sent, taken = "status = 'sent', sent_at = now()", "status = 'processing', claimed_at = now(), claimed_by = 'replika-1'"

	w, id := approved()
	check(w, "going out", id, handlers.SendStatusSending, "", 0)
	control(w, id, "pause")
	check(w, "paused", id, handlers.SendStatusSending, "paused", 3)
	row(w, id, "ayse@example.org", sent)
	row(w, id, "mehmet@example.org", taken)
	check(w, "paused, one gone and one being sent", id, handlers.SendStatusSending, "paused", 2)
	control(w, id, "resume")
	check(w, "resumed", id, handlers.SendStatusSending, "", 0)
	control(w, id, "pause")
	row(w, id, "mehmet@example.org", "status = 'failed', error = 'smtp: RCPT TO 550 5.1.1'")
	check(w, "paused, one refused", id, handlers.SendStatusFailed, "paused", 1)
	row(w, id, "zeynep@example.org", sent)
	check(w, "paused with nobody left", id, handlers.SendStatusFailed, "", 0)

	w, id = approved()
	row(w, id, "ayse@example.org", sent)
	row(w, id, "mehmet@example.org", taken)
	control(w, id, "pause")
	control(w, id, "cancel")
	check(w, "cancelled while one was being sent", id, handlers.SendStatusSending, "cancelled_partway", 1)
	row(w, id, "mehmet@example.org", sent)
	check(w, "cancelled partway", id, handlers.SendStatusSent, "cancelled_partway", 1)

	w = newNewsScheduleWorld(t)
	task := w.schedule(newsSend("kayitlar", "members"))
	reader := bearer(t, yk, false, "skynotify:access", "skynotify:mails:read")
	if _, report, raw := w.report(reader, task.String()); report.Status != handlers.SendStatusScheduled || report.Stopped != nil || report.Remaining != nil {
		t.Errorf("waiting for its time: %s", raw)
	}
	control(w, task, "cancel")
	if _, report, raw := w.report(reader, task.String()); report.Status != handlers.SendStatusCancelled || report.CancelledAt == nil ||
		report.Stopped == nil || *report.Stopped != "cancelled_before_time" || !strings.Contains(raw, `"remaining":null`) {
		t.Errorf("cancelled before its time: %s", raw)
	}
}

// The send list finds a News send by its audience's name as it shows it, in any
// case, in either order, and the count says as many; a team's Group path, which
// it does not show, finds none.
func TestANewsSendIsFoundByItsAudience(t *testing.T) {
	w := newNewsScheduleWorld(t)
	w.audiences.answers["year_members:"+thisSeason] = yearMembers()
	w.edit("yarin", func(r *news.Record) {
		*r = news.Record{Slug: "yarin", Version: 1, Title: "Yarın", Body: "b", Kind: news.KindAnnouncement, Audience: news.AudiencePublic}
	})
	send := func(body map[string]any) uuid.UUID {
		t.Helper()
		s := w.post(w.token, body)
		if s.status != fiber.StatusCreated {
			t.Fatalf("send: %d %s", s.status, s.raw)
		}
		return s.result.ID
	}
	team := send(newsSend("kayitlar", "teams", "/UYELER/ARGE/WEBLAB"))
	everyone := send(newsSend("kayitlar", "members"))
	year := w.schedule(yearSend("yarin", thisSeason))
	extra := send(newsSend("yarin", "teams", "/UYELER/ARGE/WEBLAB"))
	w.exec(`UPDATE mail_tasks SET source_audience = 'teams:/UYELER/ARGE/AIRLAB,/UYELER/ARGE/WEBLAB#ek-2' WHERE id = $1`, extra)
	unnamed := send(newsSend("yarin", "members"))
	w.exec(`UPDATE mail_tasks SET source_audience = $2, source_counts = '{}' WHERE id = $1`, unnamed, "year_members:"+nextSeason+"#ek-1")

	token := bearer(t, yk, false, "skynotify:access", "skynotify:mails:read")
	type listed struct {
		ID       uuid.UUID             `json:"id"`
		Audience handlers.SendAudience `json:"audience"`
		Source   *handlers.SendSource  `json:"source"`
	}
	find := func(q string, want ...uuid.UUID) {
		t.Helper()
		for _, path := range []string{"/v1/mail_tasks?", "/v1/mail_tasks?_order=asc&", "/v1/mail_tasks/report?"} {
			var items []listed
			status, header := w.get(path+url.Values{"q": {q}}.Encode(), token, &items)
			found := map[uuid.UUID]bool{}
			for _, item := range items {
				found[item.ID] = true
			}
			if status != fiber.StatusOK || len(items) != len(want) || header.Get("X-Total-Count") != itoa(len(want)) {
				t.Errorf("%s q=%q: %d, %d sends, X-Total-Count %s, want %d", path, q, status, len(items), header.Get("X-Total-Count"), len(want))
			}
			for _, id := range want {
				if !found[id] {
					t.Errorf("%s q=%q does not find %s", path, q, id)
				}
			}
		}
	}
	for _, q := range []string{"Kayıtlı herkes", "KAYITLI HERKES", "kayitli"} {
		find(q, everyone)
	}
	for _, q := range []string{"2026–2027 yılı üyeleri", "2026-2027 YILI ÜYELERİ"} {
		find(q, year)
	}
	find("Yılın üyeleri", unnamed)
	find("weblab", team, extra)
	find("AİRLAB", extra)
	find("airlab, weblab", extra)
	find("/UYELER/")
	find("arge")
	find("ek-")

	// Whatever name the list shows, it finds the send by it: the name is Go's
	// (newsAudienceName), the search has its own in SQL. Every type a send takes
	// is here; a new one fails until it has a send above and a name in both.
	var all []listed
	if status, _ := w.get("/v1/mail_tasks", token, &all); status != fiber.StatusOK || len(all) != 5 {
		t.Fatalf("the list: %d, %d sends", status, len(all))
	}
	shown := map[string]bool{}
	for _, item := range all {
		shown[item.Source.AudienceType] = true
		var items []listed
		w.get("/v1/mail_tasks?"+url.Values{"q": {*item.Audience.Name}}.Encode(), token, &items)
		found := false
		for _, got := range items {
			found = found || got.ID == item.ID
		}
		if !found {
			t.Errorf("%q does not find its send", *item.Audience.Name)
		}
	}
	audience, _ := reflect.TypeFor[requests.NewsSendAudience]().FieldByName("Type")
	_, types, _ := strings.Cut(audience.Tag.Get("validate"), "oneof=")
	if len(strings.Fields(types)) == 0 {
		t.Fatal("the types a send takes are not read")
	}
	for _, name := range strings.Fields(types) {
		if !shown[name] {
			t.Errorf("no send here goes to %s: its name is not searched", name)
		}
	}
}
