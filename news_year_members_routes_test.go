package main

import (
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/news"
)

const (
	thisSeason = "2a000000-0000-4000-8000-000000002627"
	nextSeason = "2a000000-0000-4000-8000-000000002728"
)

// yearWorld is newsWorld whose core has the year's members: Zeynep, who has
// an account alone besides, and a paid Yeni; three more have no account.
func yearWorld(t *testing.T) (*newsWorld, string) {
	t.Helper()
	w, token := resendWorld(t)
	reason := "2026–2027 yılı üyesi olduğun için"
	w.audiences.answers["year_members:"+thisSeason] = news.Audience{
		People: []news.Person{
			member("1a000000-0000-4000-8000-000000000003", "zeynep@example.org", reason, "club:duyuru"),
			member("1a000000-0000-4000-8000-000000000009", "odeyen@example.org", reason, "club:duyuru"),
		},
		Counts: news.Counts{Members: 2, Total: 2}, Skipped: news.Skipped{OptedOut: 1, NoAccount: 3},
		Year: &news.Year{SeasonID: thisSeason, Label: "2026–2027"},
	}
	return w, token
}

// yearSend is newsSend to a year's members; without a year with an empty one.
func yearSend(slug, season string) map[string]any {
	audience := map[string]any{"type": "year_members"}
	if season != "" {
		audience["season_id"] = season
	}
	return map[string]any{"slug": slug, "audience": audience, "format": "full", "commercial_content_absent": true}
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
	if before.Counts.Total != 2 || before.Counts.Skipped.NoAccount != 3 || before.Counts.Year == nil || *before.Counts.Year != (handlers.NewsSendYear{SeasonID: thisSeason, Label: "2026–2027"}) {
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
