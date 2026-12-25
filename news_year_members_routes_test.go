package main

import (
	"context"
	"encoding/json"
	"errors"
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
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/news"
)

const (
	thisSeason = "2a000000-0000-4000-8000-000000002627"
	nextSeason = "2a000000-0000-4000-8000-000000002728"
)

// yearWorld is newsWorld whose core has the year's members: Zeynep, who has
// an account alone besides, and a paid Yeni; three more have no account, whom
// this core, from before it named them, leaves out.
func yearWorld(t *testing.T) (*newsWorld, string) {
	t.Helper()
	w, token := resendWorld(t)
	w.audiences.answers["year_members:"+thisSeason] = yearMembers()
	return w, token
}

func yearMembers() news.Audience {
	reason := "2026–2027 yılı üyesi olduğun için"
	return news.Audience{
		People: []news.Person{
			member("1a000000-0000-4000-8000-000000000003", "zeynep@example.org", reason, "club:duyuru"),
			member("1a000000-0000-4000-8000-000000000009", "odeyen@example.org", reason, "club:duyuru"),
		},
		Counts: news.Counts{Members: 2, Total: 2}, Skipped: news.Skipped{OptedOut: 1, NoAccount: 3},
		Year: &news.Year{SeasonID: thisSeason, Label: "2026–2027"},
	}
}

// yearSend is newsSend to a year's members; without a year with an empty one.
func yearSend(slug, season string) map[string]any {
	audience := map[string]any{"type": "year_members"}
	if season != "" {
		audience["season_id"] = season
	}
	return map[string]any{"slug": slug, "audience": audience, "format": "full", "commercial_content_absent": true}
}

// recordsUnread is what the real client makes of core not reading the
// membership records now.
func recordsUnread(t *testing.T) error {
	t.Helper()
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"code":"audience_year_members_unavailable"}`)
	}))
	defer core.Close()
	_, err := news.NewCore(core.URL, staticTokens{}, nil).Resolve(context.Background(),
		news.AudienceRequest{Type: news.AudienceTypeYearMembers, SeasonID: thisSeason, NewsKind: news.KindAnnouncement, Visibility: news.AudiencePublic})
	if err == nil {
		t.Fatal("an audience came from records core could not read")
	}
	return err
}

func (w *newsWorld) wroteNothing(when string) {
	w.t.Helper()
	if n := w.count(`SELECT count(*) FROM mail_tasks`) + w.count(`SELECT count(*) FROM mail_queue`); n != 0 {
		w.t.Fatalf("%s: %d rows were written", when, n)
	}
}

// The count of a year's members names the year; a send that names it goes to
// them, once, and says which year it was. Who got it as a year member does
// not get it again as someone registered.
func TestANewsRecordGoesToTheYearsMembers(t *testing.T) {
	w, token := yearWorld(t)
	counted := w.postTo("/v1/news_sends/count", token, map[string]any{"slug": "kayitlar", "audience": map[string]any{"type": "year_members"}})
	var before handlers.NewsSendCount
	if err := json.Unmarshal(counted.raw, &before); err != nil || counted.status != fiber.StatusOK {
		t.Fatalf("count: %d %s", counted.status, counted.raw)
	}
	if before.Counts.Total != 2 || before.Counts.WithoutAccount != 0 || before.Counts.Skipped.NoAccount != 3 || before.Counts.Year == nil || *before.Counts.Year != (handlers.NewsSendYear{SeasonID: thisSeason, Label: "2026–2027"}) {
		t.Fatalf("count = %s", counted.raw)
	}

	sent := w.post(token, yearSend("kayitlar", before.Counts.Year.SeasonID))
	if sent.status != fiber.StatusCreated || sent.result.Queued != 2 || sent.result.Counts.Skipped.NoAccount != 3 || sent.result.Counts.Year == nil {
		t.Fatalf("send: %d %s", sent.status, sent.raw)
	}
	if asked := w.audiences.asked[0]; asked.Type != "year_members" || asked.SeasonID != thisSeason || asked.Teams != nil || asked.NewsKind != "duyuru" || asked.Visibility != "herkes" {
		t.Fatalf("core was asked %+v", asked)
	}
	if n := w.count(`SELECT count(*) FROM mail_tasks WHERE id = $1 AND source_audience = 'year_members:' || $2 AND category = 'club:duyuru'
		AND source_counts -> 'year' ->> 'label' = '2026–2027'`, sent.result.ID, thisSeason); n != 1 {
		t.Fatal("the send does not keep its audience and year")
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1 AND recipient_email = 'odeyen@example.org' AND status = 'pending'
		AND body_html LIKE '%2026–2027 yılı üyesi olduğun için%' AND list_unsubscribe_url LIKE '%?t=09'`, sent.result.ID); n != 1 {
		t.Fatal("the mail does not say why it came, or has no link out")
	}
	var page newsSource
	if status, _ := w.get("/v1/mail_tasks/"+sent.result.ID.String(), bearer(t, yk, false, "skynotify:access", "skynotify:mails:read"), &page); status != fiber.StatusOK ||
		page.Source == nil || page.Source.AudienceType != "year_members" || len(page.Source.Teams) != 0 || page.Source.Year == nil || page.Source.Year.Label != "2026–2027" {
		t.Fatalf("the send's page: %d %+v", status, page.Source)
	}

	// Counted again it is the send there already is, with and without the year.
	for _, season := range []string{"", thisSeason} {
		body := yearSend("kayitlar", season)
		s := w.postTo("/v1/news_sends/count", token, map[string]any{"slug": body["slug"], "audience": body["audience"]})
		var after handlers.NewsSendCount
		if err := json.Unmarshal(s.raw, &after); err != nil || after.AlreadySentTaskID == nil || *after.AlreadySentTaskID != sent.result.ID {
			t.Errorf("count after, year %q: %s", season, s.raw)
		}
	}
	if again := w.post(token, yearSend("kayitlar", thisSeason)); again.status != fiber.StatusConflict || again.error.Code != "news_send.already_sent" {
		t.Fatalf("again: %d %s", again.status, again.raw)
	}

	everyone := w.post(token, newsSend("kayitlar", "members"))
	if everyone.status != fiber.StatusCreated || everyone.result.Queued != 2 || everyone.result.Counts.AlreadyReceived != 1 || everyone.result.Counts.Year != nil {
		t.Fatalf("everyone after: %d %s", everyone.status, everyone.raw)
	}
	w.nobodyTwice()
}

// Without a year, with one that is over, or with a core that cannot answer,
// nothing is sent, and core is never asked for another audience.
func TestASendToAYearsMembersNeverWidens(t *testing.T) {
	w, token := yearWorld(t)
	preparer := personBearer(t, yk, "hazirlayan@example.org", "Hazırlayan", "skynotify:access", "skynotify:mails:write")
	service := bearer(t, newsService, true, newsServiceRoles...)
	approved := func(season string) map[string]any {
		body := yearSend("kayitlar", season)
		maps.Copy(body, map[string]any{"expected_version": 3, "approved_in": "core", "approved_by": approver, "requested_by": submitter})
		return body
	}
	teamsToo := yearSend("kayitlar", thisSeason)
	teamsToo["audience"].(map[string]any)["teams"] = []string{"/UYELER/ARGE/WEBLAB"}
	yearOfMembers := newsSend("kayitlar", "members")
	yearOfMembers["audience"].(map[string]any)["season_id"] = thisSeason
	for name, test := range map[string]struct {
		got    newsSent
		status int
		code   string
	}{
		"a send without its year":           {w.post(token, yearSend("kayitlar", "")), fiber.StatusBadRequest, "news_send.year_invalid"},
		"an approved send without its year": {w.approve(service, "yilsiz", approved("")).newsSent, fiber.StatusBadRequest, "news_send.year_invalid"},
		"members with a year":               {w.post(token, yearOfMembers), fiber.StatusBadRequest, "news_send.year_invalid"},
		"a year with teams":                 {w.post(token, teamsToo), fiber.StatusBadRequest, "news_send.teams_invalid"},
	} {
		if test.got.status != test.status || test.got.error.Code != test.code {
			t.Errorf("%s: %d %s, want %d %s", name, test.got.status, test.got.raw, test.status, test.code)
		}
	}
	if len(w.audiences.asked) != 0 {
		t.Fatalf("core was asked %+v for a refused request", w.audiences.asked)
	}

	for name, test := range map[string]struct {
		core   error
		status int
		code   string
	}{
		"no year now":           {news.ErrYearNotSet, fiber.StatusConflict, "news_send.year_not_set"},
		"another year now":      {news.ErrYearChanged, fiber.StatusConflict, "news_send.year_changed"},
		"off, or an older core": {errors.New("core refused the audience: 400 audience_invalid"), fiber.StatusServiceUnavailable, "news_send.audience_unavailable"},
		"core does not answer":  {errors.New("core did not answer"), fiber.StatusServiceUnavailable, "news_send.audience_unavailable"},
		"records unread now":    {recordsUnread(t), fiber.StatusServiceUnavailable, "news_send.audience_unavailable"},
	} {
		w.audiences.err = test.core
		body := yearSend("kayitlar", thisSeason)
		for doing, got := range map[string]newsSent{
			"send":     w.post(token, body),
			"approved": w.approve(service, strings.NewReplacer(" ", "-", ",", "").Replace(name), approved(thisSeason)).newsSent,
			"count":    w.postTo("/v1/news_sends/count", preparer, map[string]any{"slug": "kayitlar", "audience": body["audience"]}),
			"preview":  w.postTo("/v1/news_sends/preview", preparer, body),
			"test":     w.postTo("/v1/news_sends/test", preparer, body),
		} {
			if got.status != test.status || got.error.Code != test.code {
				t.Errorf("%s, %s: %d %s, want %d %s", name, doing, got.status, got.raw, test.status, test.code)
			}
		}
	}
	for _, asked := range w.audiences.asked {
		if asked.Type != news.AudienceTypeYearMembers || asked.SeasonID != thisSeason {
			t.Errorf("core was asked %+v instead", asked)
		}
	}
	w.wroteNothing("after every refusal")

	// The next year's members are another audience: nobody here.
	w.audiences.err = nil
	if s := w.post(token, yearSend("kayitlar", nextSeason)); s.status != fiber.StatusUnprocessableEntity || s.error.Code != "news_send.no_recipients" {
		t.Errorf("the next year: %d %s", s.status, s.raw)
	}
	w.wroteNothing("the next year")
}

// A preview and a test mail say the year, as the mail of its members will.
func TestAYearsMembersPreviewNamesTheYear(t *testing.T) {
	w, _ := yearWorld(t)
	preparer := personBearer(t, yk, "hazirlayan@example.org", "Hazırlayan", "skynotify:access", "skynotify:mails:write")
	for _, season := range []string{"", thisSeason} {
		s := w.postTo("/v1/news_sends/preview", preparer, yearSend("kayitlar", season))
		var rendered mailer.Rendered
		if err := json.Unmarshal(s.raw, &rendered); err != nil || s.status != fiber.StatusOK || !strings.Contains(rendered.HTML, "2026–2027 yılı üyesi olduğun için · Kulüp geneli · Duyurular") {
			t.Errorf("preview, year %q: %d %s", season, s.status, s.raw)
		}
	}
	if s := w.postTo("/v1/news_sends/test", preparer, yearSend("kayitlar", thisSeason)); s.status != fiber.StatusCreated {
		t.Fatalf("test: %d %s", s.status, s.raw)
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE recipient_email = 'hazirlayan@example.org' AND body_html LIKE '%2026–2027 yılı üyesi olduğun için%'`); n != 1 {
		t.Fatal("the test mail does not name the year")
	}
}

// An approved send goes to the year's members core named when it was
// approved, and its extra send asks for the same year's: once the year is
// over, for nobody.
func TestAnApprovedSendAndItsExtraKeepTheirYear(t *testing.T) {
	w, token := yearWorld(t)
	body := yearSend("kayitlar", thisSeason)
	maps.Copy(body, map[string]any{"expected_version": 3, "approved_in": "core", "approved_by": approver, "requested_by": submitter})
	first := w.approve(bearer(t, newsService, true, newsServiceRoles...), "yil", body)
	if first.status != fiber.StatusCreated || first.result.Queued != 2 {
		t.Fatalf("approved: %d %s", first.status, first.raw)
	}
	w.finish(first.result.ID)

	w.audience("year_members:"+thisSeason, func(people []news.Person) []news.Person { return append(people, newMember("51")) })
	extra := w.resend(token, first.result.ID)
	if extra.status != fiber.StatusCreated || extra.result.Queued != 1 {
		t.Fatalf("extra: %d %s", extra.status, extra.raw)
	}
	if asked := w.audiences.asked[len(w.audiences.asked)-1]; asked.Type != "year_members" || asked.SeasonID != thisSeason {
		t.Fatalf("the extra send asked for %+v", asked)
	}
	w.finish(extra.result.ID)
	sends := w.count(`SELECT count(*) FROM mail_tasks`)
	w.audiences.err = news.ErrYearChanged
	if s := w.resend(token, first.result.ID); s.status != fiber.StatusConflict || s.error.Code != "news_send.year_changed" {
		t.Fatalf("the year is over: %d %s", s.status, s.raw)
	}
	if n := w.count(`SELECT count(*) FROM mail_tasks`); n != sends {
		t.Fatal("a send was written after the year")
	}
}

// A send scheduled to a year's members keeps that year: its page names it from
// the start, and core is asked for the same one's when it goes out. Once the
// year is another one, or there is none, it is given up at once and goes to
// nobody; a core that has the audience closed, or does not answer, is asked again.
func TestAScheduledSendToAYearsMembersKeepsItsYear(t *testing.T) {
	for name, tc := range map[string]struct {
		core  error
		code  string
		state string
	}{
		"the year goes on":       {nil, "", "fired"},
		"another year began":     {news.ErrYearChanged, "membership_year_over", "fire_failed"},
		"the year ended":         {news.ErrYearNotSet, "membership_year_over", "fire_failed"},
		"the audience is closed": {errors.New("core refused the audience: 400 audience_invalid"), "preference_unavailable", "scheduled"},
		"the records are unread": {recordsUnread(t), "preference_unavailable", "scheduled"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newNewsScheduleWorld(t)
			w.audiences.answers["year_members:"+thisSeason] = yearMembers()
			if _, err := w.store.PublishTemplateWrite(context.Background(), database.VersionAuthor{Kind: database.TemplateAuthorKindTemplateSeed},
				func(q *database.Queries) (database.Template, error) {
					return q.UpsertTemplateByKey(context.Background(), database.UpsertTemplateByKeyParams{
						Key: "mail.schedule-failed", Name: "Zamanlanmış gönderim yapılamadı", Subject: "Yapılamadı",
						HtmlContent:      "<p>{{.AudienceName}} | {{.Reason}} | {{.ReasonText}}</p>",
						PlainTextContent: "{{.Reason}}", ReactEmailContent: "{}", ContractRequiredVariables: []byte("[]"),
					})
				}); err != nil {
				t.Fatal(err)
			}
			task := w.schedule(yearSend("kayitlar", thisSeason))
			if page := w.page(task); page.Source.AudienceType != "year_members" || page.Source.Year == nil || *page.Source.Year != (handlers.NewsSendYear{SeasonID: thisSeason, Label: "2026–2027"}) {
				t.Fatalf("before its time its page says %+v", page.Source)
			}
			if s := w.postTo(scheduleNewsPath, w.token, with(yearSend("kayitlar", thisSeason), map[string]any{"scheduled_at": at(time.Hour)})); s.status != fiber.StatusConflict || s.error.Code != "news_send.already_scheduled" {
				t.Errorf("a second one: %d %s", s.status, s.raw)
			}

			reader := bearer(t, yk, false, "skynotify:access", "skynotify:mails:read")
			if status, report, raw := w.report(reader, task.String()); status != fiber.StatusOK || report.Status != handlers.SendStatusScheduled ||
				report.ScheduledAt == nil || !report.ScheduledAt.Equal(w.page(task).Schedule.ScheduledAt) || !strings.Contains(raw, `"fire_error":null`) {
				t.Errorf("its report before its time: %d %s", status, raw)
			}

			w.elapse(task, 12*time.Minute)
			w.audiences.err = tc.core
			fired, went := w.fire(), 0
			if tc.core == nil {
				went = 1
			}
			if page := w.page(task); fired != went || page.Schedule.State != tc.state || page.error() != tc.code || page.Source.Year == nil {
				t.Fatalf("%d fired, %s %q, want %s %q", fired, page.Schedule.State, page.error(), tc.state, tc.code)
			}
			// The report says why only once it is given up, and when only while it waits.
			why := map[bool]string{true: tc.code}[tc.state == "fire_failed"]
			_, report, raw := w.report(reader, task.String())
			if (report.FireError != nil) != (why != "") || why != "" && *report.FireError != why || (report.ScheduledAt != nil) != (tc.state == "scheduled") {
				t.Errorf("its report after: %s", raw)
			}
			if asked := w.audiences.asked[len(w.audiences.asked)-1]; asked.Type != news.AudienceTypeYearMembers || asked.SeasonID != thisSeason || asked.Teams != nil {
				t.Errorf("core was asked for %+v", asked)
			}
			if n := w.count(`SELECT count(*) FROM mail_queue WHERE source_ref IS NOT NULL`); n != 2*went {
				t.Errorf("%d rows, want %d", n, 2*went)
			}
			told := w.count(`SELECT count(*) FROM mail_queue WHERE recipient_email = $1 AND body_html LIKE '%2026–2027 yılı üyeleri | membership_year_over | Seçilen üyelik yılı%'`, yusuf.email)
			if want := map[bool]int{true: 1}[tc.state == "fire_failed"]; told != want {
				t.Errorf("the sender was told %d times, want %d", told, want)
			}
			if tc.state == "scheduled" {
				// Core reads them again: the same send goes.
				w.audiences.err = nil
				w.elapse(task, 2*time.Minute)
				if fired, page := w.fire(), w.page(task); fired != 1 || page.Schedule.State != "fired" {
					t.Errorf("tried again: %d fired, %s %q", fired, page.Schedule.State, page.error())
				}
			}
		})
	}
	w := newNewsScheduleWorld(t)
	if s := w.postTo(scheduleNewsPath, w.token, with(yearSend("kayitlar", ""), map[string]any{"scheduled_at": at(time.Hour)})); s.status != fiber.StatusBadRequest || s.error.Code != "news_send.year_invalid" {
		t.Errorf("without its year: %d %s", s.status, s.raw)
	}
}

// core's approval of a newer version takes a scheduled send to the same year's
// members, and leaves one to another audience alone.
func TestAnApprovalForAYearsMembersTakesTheirScheduledSend(t *testing.T) {
	w := newNewsScheduleWorld(t)
	w.audiences.answers["year_members:"+thisSeason] = yearMembers()
	ofYear, everyone := w.schedule(yearSend("kayitlar", thisSeason)), w.schedule(newsSend("kayitlar", "members"))
	w.edit("kayitlar", func(r *news.Record) { r.Version = 4 })
	body := with(yearSend("kayitlar", thisSeason), map[string]any{"expected_version": 4, "approved_in": "core", "approved_by": approver, "requested_by": submitter})
	if s := w.approve(bearer(t, newsService, true, newsServiceRoles...), "yil-v4", body); s.status != fiber.StatusCreated || s.result.ID != ofYear || s.result.Status != "scheduled" {
		t.Fatalf("approve: %d %s", s.status, s.raw)
	}
	if year, all := w.page(ofYear), w.page(everyone); year.Source.Version != 4 || year.Source.Year == nil || all.Source.Version != 3 || all.Source.Year != nil {
		t.Errorf("the year's send %+v, everyone's %+v", year.Source, all.Source)
	}
}

// Every read of a News send names its audience, whatever is left of its
// content, and never one of its people; a mail to one person
// still names that person.
func TestANewsSendIsListedByItsAudience(t *testing.T) {
	w := newNewsScheduleWorld(t)
	w.audiences.answers["year_members:"+thisSeason] = yearMembers()
	want := map[uuid.UUID]string{}
	send := func(body map[string]any, name string) uuid.UUID {
		t.Helper()
		s := w.post(w.token, body)
		if s.status != fiber.StatusCreated {
			t.Fatalf("%s: %d %s", name, s.status, s.raw)
		}
		want[s.result.ID] = name
		return s.result.ID
	}
	send(newsSend("kayitlar", "teams", "/UYELER/ARGE/WEBLAB"), "WEBLAB")
	send(newsSend("kayitlar", "members"), "Kayıtlı herkes")
	w.audience("year_members:"+thisSeason, func(people []news.Person) []news.Person { return append(people, newMember("51")) })
	old := send(yearSend("kayitlar", thisSeason), "2026–2027 yılı üyeleri")
	w.finish(old)
	w.exec(`UPDATE mail_tasks SET body_variables = '{}', content_cleared_at = now() WHERE id = $1`, old)
	w.edit("yarin", func(r *news.Record) {
		*r = news.Record{Slug: "yarin", Version: 1, Title: "Yarın", Body: "b", Kind: news.KindAnnouncement, Audience: news.AudiencePublic}
	})
	want[w.schedule(yearSend("yarin", thisSeason))] = "2026–2027 yılı üyeleri"
	single := uuid.New()
	w.exec(`INSERT INTO mail_tasks (id, sent_by, body_variables) VALUES ($1, 'svc', '{}')`, single)
	w.exec(`INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body) VALUES ($1, 'Tek Kişi', 'tek@example.org', 'k', 'g')`, single)

	type listed struct {
		ID       uuid.UUID             `json:"id"`
		Audience handlers.SendAudience `json:"audience"`
	}
	check := func(where string, items []listed) {
		t.Helper()
		seen := 0
		for _, item := range items {
			to := item.Audience
			if item.ID == single {
				if to.Kind != "single" || to.Name != nil || to.RecipientFullName == nil || *to.RecipientFullName != "Tek Kişi" || to.RecipientEmail == nil {
					t.Errorf("%s: the mail to one person reads %+v", where, to)
				}
				continue
			}
			seen++
			if to.Kind != "mailing_list" || to.Name == nil || *to.Name != want[item.ID] || to.MailListID != nil || to.Source != nil || to.RecipientFullName != nil || to.RecipientEmail != nil {
				t.Errorf("%s: a send to %q reads %+v", where, want[item.ID], to)
			}
		}
		if seen != len(want) {
			t.Errorf("%s: %d News sends, want %d", where, seen, len(want))
		}
	}
	token := bearer(t, yk, false, "skynotify:access", "skynotify:mails:read")
	for _, path := range []string{"/v1/mail_tasks", "/v1/mail_tasks/report"} {
		var items []listed
		if status, _ := w.get(path, token, &items); status != fiber.StatusOK {
			t.Fatalf("%s: %d", path, status)
		}
		check(path, items)
	}
	var summary struct {
		RecentSends []listed `json:"recent_sends"`
	}
	if status, _ := w.get("/v1/mail_tasks/summary", token, &summary); status != fiber.StatusOK {
		t.Fatalf("the summary: %d", status)
	}
	check("the summary", summary.RecentSends)
	var pages []listed
	for id := range want {
		var page listed
		if status, _ := w.get("/v1/mail_tasks/"+id.String(), token, &page); status != fiber.StatusOK {
			t.Fatalf("a send's page: %d", status)
		}
		pages = append(pages, page)
	}
	check("the pages", pages)
}
