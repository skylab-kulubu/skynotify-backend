package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/consent"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/news"
	"github.com/skylab-kulubu/skynotify-backend/internal/unsubscribe"
)

// News mail to the members of the current year who have no account yet
// (docs/gonderim-kaynaklari.md, "Hesabını açmamış üye").

// addressOwners is core's word on whose an address is now: the account's
// subject by address, nobody's when it is not here.
type addressOwners struct {
	mu       sync.Mutex
	accounts map[string]string
	err      error
	asked    []string
}

func (o *addressOwners) Resolve(_ context.Context, category string, recipients []consent.Recipient) ([]consent.Result, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.err != nil {
		return nil, o.err
	}
	results := make([]consent.Result, len(recipients))
	for i, r := range recipients {
		o.asked = append(o.asked, category+" "+r.Email)
		if sub, ok := o.accounts[r.Email]; ok {
			results[i] = consent.Result{Matched: true, Sub: sub, Allowed: true, UnsubscribeURL: "https://core.example/u?t=x"}
		}
	}
	return results, nil
}

// addressLink stands for SkyNotify's own link of an address.
func addressLink(address string) (string, bool) {
	return "https://notify.example.org/u/" + base64.RawURLEncoding.EncodeToString([]byte(address)), true
}

// paid is a member of the year without an account as core answers them.
func paid(email string) news.Person {
	return news.Person{Email: email, Name: strings.Split(email, "@")[0], Categories: []string{"club:duyuru"}, Via: "member",
		Reason: "2026–2027 yılı üyesi olduğun için", CategoryLabel: "Kulüp geneli · Duyurular"}
}

// withPaid has core add people without an account to an audience.
func (w *newsWorld) withPaid(key string, people ...news.Person) {
	w.audience(key, func(had []news.Person) []news.Person { return append(had, people...) })
	w.audiences.mu.Lock()
	defer w.audiences.mu.Unlock()
	answer := w.audiences.answers[key]
	answer.Counts.WithoutAccount += len(people)
	answer.Skipped.NoAccount = 0
	w.audiences.answers[key] = answer
}

func (w *newsWorld) opened(email, sub string) {
	w.owners.mu.Lock()
	defer w.owners.mu.Unlock()
	w.owners.accounts[email] = sub
}

func (w *newsWorld) newRecord(slug string) {
	w.edit(slug, func(r *news.Record) {
		*r = news.Record{Slug: slug, Version: 1, Title: "Başka", Body: "b", Kind: news.KindAnnouncement, Audience: news.AudiencePublic}
	})
}

// A member who paid and has no account gets the record at the address they
// gave, once: with SkyNotify's own link and the year as the reason, and no
// inbox item. An address that is an account's too, or is in two records, gets
// one mail. No address is logged.
func TestANewsRecordGoesToAMemberWithoutAnAccountOnce(t *testing.T) {
	logs := captureLogs(t)
	w := newNewsWorld(t, true, func(o *handlers.NewsSendOptions) { o.Inbox, o.InboxMetrics = true, &handlers.InboxMetrics{} })
	w.seedTemplate()
	token := bearer(t, yk, false, announcerRoles...)
	w.audiences.answers["year_members:"+thisSeason] = yearMembers()
	for _, key := range []string{"members", "year_members:" + thisSeason} {
		w.withPaid(key, paid("elif@example.net"), paid("ELIF@example.net"), paid("zeynep@example.org"))
	}

	send := newsSend("kayitlar", "members")
	send["channels"] = []string{"email", "inbox"}
	counted := w.postTo("/v1/news_sends/count", token, map[string]any{"slug": "kayitlar", "audience": send["audience"], "channels": send["channels"]})
	var before handlers.NewsSendCount
	if err := json.Unmarshal(counted.raw, &before); err != nil || counted.status != fiber.StatusOK {
		t.Fatalf("count: %d %s", counted.status, counted.raw)
	}
	if before.Counts.WithoutAccount != 3 || before.Counts.Total != 8 || before.Counts.Skipped.NoAccount != 0 || before.Inbox == nil || *before.Inbox != 5 {
		t.Fatalf("count = %s", counted.raw)
	}

	all := w.post(token, send)
	if all.status != fiber.StatusCreated || all.result.Queued != 4 || all.result.Counts.WithoutAccount != 3 || all.result.InboxCounts == nil ||
		all.result.InboxCounts.Written != 4 || all.result.InboxCounts.Skipped.NoAccount != 1 {
		t.Fatalf("send: %d %s", all.status, all.raw)
	}
	link, _ := addressLink("elif@example.net")
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1 AND recipient_email = 'elif@example.net' AND recipient_sub IS NULL
		AND status = 'pending' AND source_ref = 'news:kayitlar' AND list_unsubscribe_url = $2
		AND body_html LIKE '%2026–2027 yılı üyesi olduğun için%' AND strpos(body_html, $2) > 0`, all.result.ID, link); n != 1 {
		t.Fatal("the mail to the member without an account has not their reason or SkyNotify's link")
	}
	w.finish(all.result.ID)

	// The same record to the year's members: only who has not had it.
	year := w.post(token, yearSend("kayitlar", thisSeason))
	if year.status != fiber.StatusCreated || year.result.Queued != 1 || year.result.Counts.AlreadyReceived != 2 {
		t.Fatalf("the year's members after: %d %s", year.status, year.raw)
	}
	w.nobodyTwice()
	if said := logs.String(); strings.Contains(said, "elif") || strings.Contains(said, "notify.example.org/u/") || !strings.Contains(said, `"without_account":3`) {
		t.Errorf("the log = %s", said)
	}
}

// Without SkyNotify's link nobody without an account is mailed; they are
// counted, and the others are.
func TestANewsRecordNeverGoesWithoutAWayOut(t *testing.T) {
	w := newNewsWorld(t, true, func(o *handlers.NewsSendOptions) { o.AddressLink = func(string) (string, bool) { return "", false } })
	w.seedTemplate()
	w.withPaid("members", paid("elif@example.net"))
	s := w.post(bearer(t, yk, false, announcerRoles...), newsSend("kayitlar", "members"))
	if s.status != fiber.StatusCreated || s.result.Queued != 3 || s.result.Counts.Skipped.NoUnsubscribeURL != 2 {
		t.Fatalf("send: %d %s", s.status, s.raw)
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE recipient_email = 'elif@example.net'`); n != 0 {
		t.Fatal("a mail without a way out was queued")
	}
}

// Who got the record without an account does not get it again once they opened
// one, at whichever address it mails: by an extra send, to another audience, by
// core's approval or by a scheduled send. Who was not mailed then is.
func TestAnAccountOpenedSinceGetsTheRecordNoSecondTime(t *testing.T) {
	const elif = "1a000000-0000-4000-8000-000000000061"
	w := newNewsScheduleWorld(t)
	w.audiences.answers["year_members:"+thisSeason] = yearMembers()
	w.withPaid("members", paid("elif@example.net"))
	first := w.post(w.token, newsSend("kayitlar", "members"))
	if first.status != fiber.StatusCreated || first.result.Queued != 4 {
		t.Fatalf("first: %d %s", first.status, first.raw)
	}
	w.finish(first.result.ID)

	w.opened("elif@example.net", elif)
	account := member(elif, "elif.okul@example.org", "SKY LAB üyesi olduğun için", "club:duyuru")
	w.audience("members", func(people []news.Person) []news.Person {
		return append(slices.DeleteFunc(people, func(p news.Person) bool { return p.UserID == "" }), account, newMember("62"))
	})
	w.audience("year_members:"+thisSeason, func(people []news.Person) []news.Person { return append(people, account, newMember("63")) })
	w.audience("teams:/UYELER/ARGE/WEBLAB", func(people []news.Person) []news.Person { return append(people, account, newMember("64")) })

	extra := w.resend(w.token, first.result.ID)
	if extra.status != fiber.StatusCreated || extra.result.Queued != 1 || extra.result.Counts.AlreadyReceived != 4 {
		t.Fatalf("extra: %d %s", extra.status, extra.raw)
	}
	body := yearSend("kayitlar", thisSeason)
	maps.Copy(body, map[string]any{"expected_version": 3, "approved_in": "core", "approved_by": approver, "requested_by": submitter})
	approved := w.approve(bearer(t, newsService, true, newsServiceRoles...), "yil", body)
	if approved.status != fiber.StatusCreated || approved.result.Queued != 2 || approved.result.Counts.AlreadyReceived != 2 {
		t.Fatalf("approved: %d %s", approved.status, approved.raw)
	}
	task := w.schedule(newsSend("kayitlar", "teams", "/UYELER/ARGE/WEBLAB"))
	w.elapse(task, 12*time.Minute)
	if fired := w.fire(); fired != 1 {
		t.Fatalf("%d fired, want 1", fired)
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1`, task); n != 1 {
		t.Fatalf("the scheduled send wrote %d rows, want 1", n)
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE recipient_sub = $1`, elif); n != 0 {
		t.Fatal("the account opened since got the record again")
	}
	w.nobodyTwice()
	if asked := w.owners.asked; len(asked) == 0 || asked[0] != "club:duyuru elif@example.net" {
		t.Errorf("core was asked whose %v are", asked)
	}
}

// Whose mail never went, and never will by a retry, gets the record once they
// opened an account, by the first extra send: a passing failure of a send that
// was cancelled or is past its retry window. A mail that may have gone, or that
// a retry can still send, counts as received.
func TestAnAccountOpenedSinceGetsTheRecordThatNeverWent(t *testing.T) {
	const elif, deniz = "1a000000-0000-4000-8000-000000000061", "1a000000-0000-4000-8000-000000000062"
	for name, tc := range map[string]struct {
		over func(w *newsWorld, id uuid.UUID)
		goes int
	}{
		"cancelled": {func(w *newsWorld, id uuid.UUID) { w.cancels(id) }, 1},
		"retry window passed": {func(w *newsWorld, id uuid.UUID) {
			w.exec(`UPDATE mail_tasks SET created_at = now() - interval '7 days 1 minute' WHERE id = $1`, id)
		}, 1},
		"a retry may send it": {func(*newsWorld, uuid.UUID) {}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			w := newNewsScheduleWorld(t)
			w.withPaid("members", paid("elif@example.net"), paid("deniz@example.net"))
			first := w.post(w.token, newsSend("kayitlar", "members"))
			if first.status != fiber.StatusCreated || first.result.Queued != 5 {
				t.Fatalf("first: %d %s", first.status, first.raw)
			}
			w.fails(first.result.ID, "elif@example.net", "smtp_deferred: 421 4.3.2", "transient")
			w.fails(first.result.ID, "deniz@example.net", mailer.SendFailedPrefix+" graph: context deadline exceeded", "transient")
			w.finish(first.result.ID)
			tc.over(w.newsWorld, first.result.ID)

			w.opened("elif@example.net", elif)
			w.opened("deniz@example.net", deniz)
			w.audience("members", func(people []news.Person) []news.Person {
				return append(slices.DeleteFunc(people, func(p news.Person) bool { return p.UserID == "" }),
					member(elif, "elif.okul@example.org", "SKY LAB üyesi olduğun için", "club:duyuru"),
					member(deniz, "deniz.okul@example.org", "SKY LAB üyesi olduğun için", "club:duyuru"), newMember("63"))
			})
			extra := w.resend(w.token, first.result.ID)
			if extra.status != fiber.StatusCreated || extra.result.Queued != 1+tc.goes || extra.result.Counts.AlreadyReceived != 5-tc.goes {
				t.Fatalf("extra: %d %s", extra.status, extra.raw)
			}
			for sub, want := range map[string]int{elif: tc.goes, deniz: 0} {
				if n := w.count(`SELECT count(*) FROM mail_queue WHERE recipient_sub = $1`, sub); n != want {
					t.Errorf("%s has %d mails, want %d", sub, n, want)
				}
			}
			w.nobodyTwice()
		})
	}
}

// Who turned the mail off from its link gets no later record: not at that
// address, nor, once they opened an account, at its own, nor in its inbox. An
// account that only shares the club's announcements is not touched.
func TestWhoTurnedNewsOffWithoutAnAccountStaysOut(t *testing.T) {
	const elif = "1a000000-0000-4000-8000-000000000061"
	w := newNewsWorld(t, true, func(o *handlers.NewsSendOptions) { o.Inbox, o.InboxMetrics = true, &handlers.InboxMetrics{} })
	w.seedTemplate()
	token := bearer(t, yk, false, announcerRoles...)
	w.withPaid("members", paid("elif@example.net"))
	if s := w.post(token, newsSend("kayitlar", "members")); s.status != fiber.StatusCreated || s.result.Queued != 4 {
		t.Fatalf("first: %d %s", s.status, s.raw)
	}
	w.exec(`INSERT INTO mail_unsubscribes (address, stream, source) VALUES ('elif@example.net', 'duyuru', 'link'), ('mehmet@example.org', 'duyuru', 'link')`)

	w.newRecord("yarin")
	second := w.post(token, newsSend("yarin", "members"))
	if second.status != fiber.StatusCreated || second.result.Queued != 2 || second.result.Failed != 2 {
		t.Fatalf("after turning it off: %d %s", second.status, second.raw)
	}

	w.opened("elif@example.net", elif)
	w.audience("members", func(people []news.Person) []news.Person {
		return append(slices.DeleteFunc(people, func(p news.Person) bool { return p.UserID == "" }),
			member(elif, "elif.okul@example.org", "SKY LAB üyesi olduğun için", "club:duyuru"))
	})
	w.newRecord("obur")
	send := newsSend("obur", "members")
	send["channels"] = []string{"email", "inbox"}
	third := w.post(token, send)
	if third.status != fiber.StatusCreated || third.result.Queued != 2 || third.result.Counts.Skipped.OptedOut != 4 {
		t.Fatalf("with an account: %d %s", third.status, third.raw)
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE recipient_sub = $1 OR recipient_email = 'elif.okul@example.org'`, elif); n != 0 {
		t.Error("the account was mailed")
	}
	if n := w.count(`SELECT count(*) FROM inbox_items WHERE user_id = $1`, elif); n != 0 {
		t.Error("the account got an inbox item")
	}

	// Turned on again from the link's page, the next record goes.
	if removed, err := w.store.Resubscribe(context.Background(), "elif@example.net", "duyuru"); err != nil || !removed {
		t.Fatalf("resubscribe: %v %v", removed, err)
	}
	w.newRecord("son")
	if s := w.post(token, newsSend("son", "members")); s.status != fiber.StatusCreated || s.result.Queued != 3 || s.result.Counts.Skipped.OptedOut != 3 {
		t.Fatalf("turned on again: %d %s", s.status, s.raw)
	}
}

// The person's last word stands: who turned the announcement on themselves in
// the Account Center after their address was closed gets the next record there
// and in the inbox, whether the closed address is the account's own or one it
// has besides. An account alone, or a choice from before, opens nothing; and
// closing it again, by an old mail's link (its page or one-click), is the last
// word again.
func TestTurningItOnInTheAccountOpensAClosedAddress(t *testing.T) {
	const elif, mehmet = "1a000000-0000-4000-8000-000000000061", "1a000000-0000-4000-8000-000000000002"
	w := newNewsWorld(t, true, func(o *handlers.NewsSendOptions) { o.Inbox, o.InboxMetrics = true, &handlers.InboxMetrics{} })
	w.seedTemplate()
	token := bearer(t, yk, false, announcerRoles...)
	w.withPaid("members", paid("elif@example.net"))
	if s := w.post(token, newsSend("kayitlar", "members")); s.status != fiber.StatusCreated || s.result.Queued != 4 {
		t.Fatalf("first: %d %s", s.status, s.raw)
	}
	w.exec(`INSERT INTO mail_unsubscribes (address, stream, source, created_at)
		SELECT unnest(ARRAY ['elif@example.net', 'mehmet@example.org']), 'duyuru', 'link', now() - interval '2 hours'`)
	closed := time.Now().Add(-2 * time.Hour)
	ring, err := unsubscribe.NewRing(1, map[byte][]byte{1: bytes.Repeat([]byte{1}, unsubscribe.KeySize)})
	if err != nil {
		t.Fatal(err)
	}
	cfg := unsubscribe.Config{On: true, BaseURL: "https://api.example.org", AccountURL: unsubscribe.DefaultAccountURL, Ring: ring}
	links := fiber.New(fiber.Config{ErrorHandler: errorHandler})
	handlers.NewUnsubscribePublicHandler(w.store, cfg).Register(links)
	w.opened("elif@example.net", elif)
	w.audience("members", func(people []news.Person) []news.Person {
		return append(slices.DeleteFunc(people, func(p news.Person) bool { return p.UserID == "" }),
			member(elif, "elif.okul@example.org", "SKY LAB üyesi olduğun için", "club:duyuru"))
	})

	for _, step := range []struct {
		slug     string
		turnedOn time.Time
		again    bool
		goes     int
	}{
		{"hesap-acti", time.Time{}, false, 0},
		{"onceden-acmisti", closed.Add(-time.Hour), false, 0},
		{"kendisi-acti", closed.Add(time.Hour), false, 1},
		{"yeniden-kapatti", closed.Add(time.Hour), true, 0},
	} {
		if step.again {
			for address, leave := range map[string]url.Values{
				"elif@example.net":   {"eylem": {"cikis"}},
				"mehmet@example.org": {"List-Unsubscribe": {"One-Click"}},
			} {
				link, ok := cfg.Link(address)
				if !ok {
					t.Fatal("no link")
				}
				path := strings.TrimPrefix(link, cfg.BaseURL)
				if _, page := call(t, links, fiber.MethodGet, path); !strings.Contains(page, `value="cikis"`) || strings.Contains(page, "almayacak") {
					t.Errorf("%s cannot leave again: %s", address, page)
				}
				request := httptest.NewRequest(fiber.MethodPost, path, strings.NewReader(leave.Encode()))
				request.Header.Set(fiber.HeaderContentType, fiber.MIMEApplicationForm)
				if response, err := links.Test(request); err != nil || response.StatusCode != fiber.StatusOK {
					t.Fatalf("%s leaves: %v %v", address, response, err)
				}
			}
		}
		w.audience("members", func(people []news.Person) []news.Person {
			for i := range people {
				if people[i].UserID == elif || people[i].UserID == mehmet {
					people[i].TurnedOnAt = step.turnedOn
				}
			}
			return people
		})
		w.newRecord(step.slug)
		send := newsSend(step.slug, "members")
		send["channels"] = []string{"email", "inbox"}
		s := w.post(token, send)
		if s.status != fiber.StatusCreated {
			t.Fatalf("%s: %d %s", step.slug, s.status, s.raw)
		}
		for _, sub := range []string{elif, mehmet} {
			if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1 AND recipient_sub = $2 AND status = 'pending'`, s.result.ID, sub); n != step.goes {
				t.Errorf("%s: %s has %d mails, want %d", step.slug, sub, n, step.goes)
			}
			if n := w.count(`SELECT count(*) FROM inbox_items WHERE task_id = $1 AND user_id = $2`, s.result.ID, sub); n != step.goes {
				t.Errorf("%s: %s has %d inbox items, want %d", step.slug, sub, n, step.goes)
			}
		}
	}
}

// While core does not say whose the earlier addresses are, nothing is queued:
// someone might get the record twice. A scheduled send waits and is tried again.
func TestNothingGoesWhileCoreDoesNotSayWhoseAnAddressIs(t *testing.T) {
	w := newNewsScheduleWorld(t)
	w.withPaid("members", paid("elif@example.net"))
	if s := w.post(w.token, newsSend("kayitlar", "members")); s.status != fiber.StatusCreated {
		t.Fatalf("first: %d %s", s.status, s.raw)
	}
	task := w.schedule(newsSend("kayitlar", "teams", "/UYELER/ARGE/WEBLAB"))
	w.owners.err = errors.New("core answered 503")
	sends := w.count(`SELECT count(*) FROM mail_tasks`)
	w.audiences.answers["year_members:"+thisSeason] = yearMembers()
	if s := w.post(w.token, yearSend("kayitlar", thisSeason)); s.status != fiber.StatusServiceUnavailable || s.error.Code != "news_send.audience_unavailable" {
		t.Fatalf("send: %d %s", s.status, s.raw)
	}
	w.elapse(task, 12*time.Minute)
	if fired := w.fire(); fired != 0 {
		t.Fatalf("%d fired", fired)
	}
	if page := w.page(task); page.Schedule.State != "scheduled" || page.error() != "preference_unavailable" {
		t.Errorf("the scheduled send: %s %q", page.Schedule.State, page.error())
	}
	if n := w.count(`SELECT count(*) FROM mail_tasks`); n != sends {
		t.Errorf("%d sends were written", n-sends)
	}
}

// Who turned the announcements off from another mail they got without an
// account, a notification to their address, has them off for News too once they
// open one.
func TestWhoTurnedOffFromANotificationWithoutAnAccountStaysOut(t *testing.T) {
	const elif = "1a000000-0000-4000-8000-000000000061"
	w := newNewsWorld(t, true)
	w.seedTemplate()
	w.exec(`INSERT INTO mail_unsubscribes (address, stream, source) VALUES ('elif@example.net', 'duyuru', 'link');
		INSERT INTO templates (id, key, name, subject, html_content, plain_text_content, react_email_content)
		VALUES ('7e000000-0000-4000-8000-000000000001', 'club.membership-renewal', 'Yenileme', 'Yenileme', '', '', '');
		INSERT INTO notification_types (key, required, default_channels, lane) VALUES ('club.membership-renewal', false, '{email}', 'bulk');
		INSERT INTO notifications (id, type, sent_by, idempotency_key, request_sha256)
		VALUES ('7e000000-0000-4000-8000-000000000002', 'club.membership-renewal', 'core', 'k', repeat('0', 64));
		INSERT INTO mail_tasks (id, sent_by, template_id, body_variables, notification_id)
		VALUES ('7e000000-0000-4000-8000-000000000003', 'core', '7e000000-0000-4000-8000-000000000001', '{}', '7e000000-0000-4000-8000-000000000002');
		INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status)
		VALUES ('7e000000-0000-4000-8000-000000000003', 'Elif', 'Elif@example.net', 'Yenileme', '', 'sent')`)
	w.opened("elif@example.net", elif)
	w.audience("members", func(people []news.Person) []news.Person {
		return append(people, member(elif, "elif.okul@example.org", "SKY LAB üyesi olduğun için", "club:duyuru"))
	})
	s := w.post(bearer(t, yk, false, announcerRoles...), newsSend("kayitlar", "members"))
	if s.status != fiber.StatusCreated {
		t.Fatalf("%d %s", s.status, s.raw)
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1 AND recipient_sub = $2`, s.result.ID, elif); n != 0 {
		t.Error("the account of a closed address got the record")
	}
}
