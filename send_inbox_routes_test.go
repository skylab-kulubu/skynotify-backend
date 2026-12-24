package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Nerzal/gocloak/v13"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/accessgate"
	"github.com/skylab-kulubu/skynotify-backend/internal/consent"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/news"
)

// The inbox among a send's channels (docs/inbox.md, "Elle gönderim"), through
// the routes production registers, on a real database.

// The members of the group these tests send to.
const (
	kutuAyse   = "1b000000-0000-4000-8000-000000000001"
	kutuMehmet = "1b000000-0000-4000-8000-000000000002"
	kutuZeynep = "1b000000-0000-4000-8000-000000000003"
	kutuVeli   = "1b000000-0000-4000-8000-000000000004"
	kutuDeniz  = "1b000000-0000-4000-8000-000000000005"
	kutuCan    = "1b000000-0000-4000-8000-000000000006"
)

func inboxMember(sub, name, email string) *gocloak.User {
	return &gocloak.User{ID: &sub, FirstName: &name, Email: &email}
}

// inboxGroupWorld is a schedule world with the inbox channel on and a group
// of: Ayşe, plain; Mehmet, whose address is suppressed; Zeynep, who turned
// the category off; Veli, without an address; Deniz, whose account is
// disabled; Can, who left the duyuru stream through SkyNotify's link.
func inboxGroupWorld(t *testing.T, on bool, extra ...mailer.Option) *scheduleWorld {
	t.Helper()
	w := newScheduleWorldWith(t, []handlers.MailHandlerOption{handlers.WithManualInbox(on)}, extra...)
	w.directory.groups[w.group.String()] = []*gocloak.User{
		inboxMember(kutuAyse, "Ayşe", "ayse@example.com"), inboxMember(kutuMehmet, "Mehmet", "mehmet@example.com"),
		inboxMember(kutuZeynep, "Zeynep", "zeynep@example.com"), inboxMember(kutuVeli, "Veli", ""),
		inboxMember(kutuDeniz, "Deniz", "deniz@example.com"), inboxMember(kutuCan, "Can", "can@example.com"),
	}
	w.suppress("mehmet@example.com")
	w.exec(`INSERT INTO mail_unsubscribes (address, stream, source) VALUES ('can@example.com', 'duyuru', 'link')`)
	w.core.set(func(f *routeVerdicts) {
		f.reasons = map[string]string{kutuAyse: "", kutuMehmet: "", kutuZeynep: consent.ReasonOptedOut, kutuVeli: "",
			kutuDeniz: consent.ReasonInactive, kutuCan: ""}
	})
	return w
}

func (w *scheduleWorld) groupSend(channels ...string) map[string]any {
	send := with(with(w.listSend(), duyuruFields), map[string]any{"mail_list_id": w.group})
	if channels != nil {
		send["channels"] = channels
	}
	if slices.Contains(channels, "inbox") {
		send["inbox"] = map[string]any{"title": "Buluşma cuma günü", "summary": "Saat 18.00", "link": "/events/1"}
	}
	return send
}

func inboxPeople(t *testing.T, store *database.Store, task uuid.UUID) []string {
	t.Helper()
	rows, err := store.Conn.Query(context.Background(), `SELECT user_id::text FROM inbox_items WHERE task_id = $1 ORDER BY user_id`, task)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	people := []string{}
	for rows.Next() {
		var person string
		if err := rows.Scan(&person); err != nil {
			t.Fatal(err)
		}
		people = append(people, person)
	}
	return people
}

func (w *scheduleWorld) detail(task uuid.UUID) handlers.MailTaskDetail {
	w.t.Helper()
	var detail handlers.MailTaskDetail
	if status, raw := w.call("baska", http.MethodGet, "/v1/mail_tasks/"+task.String(), nil, &detail); status != fiber.StatusOK {
		w.t.Fatalf("GET the send: %d %s", status, raw)
	}
	return detail
}

func (w *scheduleWorld) sendNow(send map[string]any) uuid.UUID {
	w.t.Helper()
	var created handlers.CreatedMailTask
	if status, raw := w.call("yusuf", http.MethodPost, "/v1/mail_tasks", send, &created); status != fiber.StatusCreated {
		w.t.Fatalf("POST /mail_tasks: %d %s", status, raw)
	}
	return created.ID
}

// Mail and inbox: an item to everyone whose account may have it, the one with
// a suppressed address and the one without any too; none to who said no or
// has no active account. What the count says before is what the send does.
func TestAGroupSendWritesInboxItemsBesideItsMail(t *testing.T) {
	written := 0
	w := inboxGroupWorld(t, true, mailer.WithInboxWritten(func(n int) { written += n }))
	want := mailer.InboxCounts{Written: 3, Skipped: mailer.InboxSkipped{Preference: 2, Disabled: 1}}

	var count handlers.SkipCount
	if status, raw := w.call("yusuf", http.MethodPost, "/v1/mail_tasks/skip-count", w.groupSend("email", "inbox"), &count); status != fiber.StatusOK ||
		count.Recipients != 5 || count.NotSent != 4 || count.Inbox == nil || *count.Inbox != want {
		t.Fatalf("the count: %d %s", status, raw)
	}
	w.nothingWritten()
	if n := w.count(`SELECT count(*) FROM inbox_items`); n != 0 {
		t.Fatalf("the count wrote %d items", n)
	}

	task := w.sendNow(w.groupSend("email", "inbox"))
	if got := inboxPeople(t, w.store, task); !slices.Equal(got, []string{kutuAyse, kutuMehmet, kutuVeli}) {
		t.Errorf("items to %v", got)
	}
	if n := w.count(`SELECT count(*) FROM inbox_items WHERE notification_type = 'operator.send' AND title = 'Buluşma cuma günü'
		AND summary = 'Saat 18.00' AND link = '/events/1' AND notification_id IS NULL AND expires_at = created_at + interval '90 days'`); n != 3 {
		t.Errorf("%d of the 3 items say what was sent", n)
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1`, task); n != 5 {
		t.Errorf("%d rows, want one for each address", n)
	}
	detail := w.detail(task)
	if !slices.Equal(detail.Channels, []string{"email", "inbox"}) || detail.InboxWritten != 3 || detail.InboxCounts == nil || *detail.InboxCounts != want ||
		detail.Inbox == nil || detail.Inbox.Title != "Buluşma cuma günü" || detail.Status != handlers.SendStatusSending {
		t.Errorf("the send reads %+v", detail)
	}
	if written != 3 {
		t.Errorf("the metric counts %d items", written)
	}

	// A cancel takes the mail back, not the items, and says how many stay.
	var cancelled handlers.MailTaskItem
	if status, raw := w.call("yusuf", http.MethodPost, "/v1/mail_tasks/"+task.String()+"/cancel", nil, &cancelled); status != fiber.StatusOK || cancelled.InboxWritten != 3 {
		t.Errorf("cancel: %d %s", status, raw)
	}
	if got := inboxPeople(t, w.store, task); len(got) != 3 {
		t.Errorf("after the cancel %d items", len(got))
	}
}

// Only the inbox: no mail is queued, the template's variables are not asked
// for, and the send reads sent. One that would reach nobody is not made.
func TestASendToTheInboxAlone(t *testing.T) {
	w := inboxGroupWorld(t, true)
	send := w.groupSend("inbox")
	delete(send, "body_variables")
	task := w.sendNow(send)
	if n := w.count(`SELECT count(*) FROM mail_queue`); n != 0 {
		t.Errorf("%d mails queued", n)
	}
	detail := w.detail(task)
	if detail.Status != handlers.SendStatusSent || detail.InboxWritten != 3 || detail.Tracking || detail.Kind != handlers.SendKindBulk {
		t.Errorf("the send reads %+v", detail)
	}
	w.refused("yusuf", http.MethodPost, "/v1/mail_tasks/"+task.String()+"/cancel", nil, fiber.StatusConflict, "mail_task.finished")

	w.directory.groups[w.group.String()] = []*gocloak.User{inboxMember(kutuZeynep, "Zeynep", "zeynep@example.com")}
	sends := w.count(`SELECT count(*) FROM mail_tasks`)
	w.refused("yusuf", http.MethodPost, "/v1/mail_tasks", send, fiber.StatusUnprocessableEntity, "send.inbox_no_recipients")
	if n := w.count(`SELECT count(*) FROM mail_tasks`); n != sends {
		t.Errorf("a send to nobody was written")
	}
}

// Off, a send that names the inbox is refused and any other is what it was;
// on, it is refused wherever there are no accounts or no channel.
func TestTheInboxChannelIsRefused(t *testing.T) {
	t.Run("off", func(t *testing.T) {
		w := inboxGroupWorld(t, false)
		w.refused("yusuf", http.MethodPost, "/v1/mail_tasks", w.groupSend("email", "inbox"), fiber.StatusBadRequest, "send.inbox_not_enabled")
		w.refused("yusuf", http.MethodPost, "/v1/mail_tasks/skip-count", w.groupSend("inbox"), fiber.StatusBadRequest, "send.inbox_not_enabled")
		w.refused("yusuf", http.MethodPost, scheduleListPath, with(w.groupSend("inbox"), map[string]any{"scheduled_at": at(time.Hour)}), fiber.StatusBadRequest, "send.inbox_not_enabled")
		w.nothingWritten()
		task := w.sendNow(w.groupSend("email"))
		if detail := w.detail(task); !slices.Equal(detail.Channels, []string{"email"}) || detail.InboxCounts != nil || detail.Inbox != nil || detail.InboxWritten != 0 {
			t.Errorf("a mail reads %+v", detail)
		}
		if n := w.count(`SELECT count(*) FROM inbox_items`); n != 0 {
			t.Errorf("%d items", n)
		}
		var mode handlers.TrackingMode
		if w.call("yusuf", http.MethodGet, "/v1/mail_tasks/tracking-mode", nil, &mode); mode.InboxAvailable {
			t.Error("the panel is told the channel is there")
		}
	})
	t.Run("on", func(t *testing.T) {
		w := inboxGroupWorld(t, true)
		text := map[string]any{"channels": []string{"email", "inbox"}, "inbox": map[string]any{"title": "x"}}
		list := with(with(w.listSend(), duyuruFields), text)
		single := with(w.singleSendTo("ayse@example.com", "Ayşe", false), with(duyuruFields, text))
		when := map[string]any{"scheduled_at": at(time.Hour)}
		for path, send := range map[string]map[string]any{
			"/v1/mail_tasks": list, scheduleListPath: with(list, when), "/v1/mail_tasks/skip-count": list,
			"/v1/mail_tasks/single": single, scheduleSinglePath: with(single, when),
		} {
			w.refused("yusuf", http.MethodPost, path, send, fiber.StatusBadRequest, "send.inbox_needs_accounts")
		}
		w.refused("elif", http.MethodPost, "/v1/mail_approvals", list, fiber.StatusBadRequest, "send.inbox_not_supported")
		w.refused("yusuf", http.MethodPost, "/v1/mail_tasks", with(w.groupSend("inbox"), map[string]any{"inbox": nil}), fiber.StatusBadRequest, "send.inbox_invalid")
		w.nothingWritten()
		var mode handlers.TrackingMode
		if w.call("yusuf", http.MethodGet, "/v1/mail_tasks/tracking-mode", nil, &mode); !mode.InboxAvailable {
			t.Error("the panel is not told the channel is there")
		}
	})
}

// A scheduled send writes its items when it fires, to who is in the group and
// wants them then, once however many processes fire it.
func TestAScheduledSendWritesItsInboxItemsWhenItFires(t *testing.T) {
	w := inboxGroupWorld(t, true)
	both := w.schedule(scheduleListPath, w.groupSend("email", "inbox"))
	alone := w.schedule(scheduleListPath, w.groupSend("inbox"))
	if n := w.count(`SELECT count(*) FROM inbox_items`); n != 0 {
		t.Fatalf("%d items before the time", n)
	}
	if detail := w.detail(both); detail.Inbox == nil || detail.InboxCounts != nil || detail.Status != handlers.SendStatusScheduled {
		t.Errorf("before its time the send reads %+v", detail)
	}
	// Ayşe leaves the group; Zeynep turns the category back on.
	w.kc.set(func(k *scheduleKeycloak) { k.groups[w.group.String()] = k.groups[w.group.String()][1:] })
	w.core.set(func(f *routeVerdicts) { f.reasons[kutuZeynep] = "" })
	want := []string{kutuMehmet, kutuZeynep, kutuVeli}
	w.elapse(both, 11*time.Minute)
	w.elapse(alone, 11*time.Minute)
	if fired := w.fire(w.first) + w.fire(w.second); fired != 2 {
		t.Fatalf("%d sends fired", fired)
	}
	for _, task := range []uuid.UUID{both, alone} {
		if got := inboxPeople(t, w.store, task); !slices.Equal(got, want) {
			t.Errorf("items to %v, want %v", got, want)
		}
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1`, alone); n != 0 {
		t.Errorf("%d mails of the send to the inbox alone", n)
	}
	if detail := w.detail(alone); detail.Status != handlers.SendStatusSent || detail.InboxWritten != 3 {
		t.Errorf("fired, it reads %+v", detail)
	}

	// Nobody left who wants it: it does not go out, and says so.
	w.kc.set(func(k *scheduleKeycloak) {
		k.groups[w.group.String()] = []*gocloak.User{inboxMember(kutuDeniz, "Deniz", "deniz@example.com")}
	})
	nobody := w.schedule(scheduleListPath, w.groupSend("inbox"))
	w.elapse(nobody, 11*time.Minute)
	if fired := w.fire(w.first); fired != 0 {
		t.Errorf("a send to nobody fired")
	}
	if send := w.read(nobody); send.Status != "fire_failed" || send.error() != "audience_empty" {
		t.Errorf("it reads %s (%s)", send.Status, send.error())
	}
}

// The variables of a scheduled send to the inbox alone are edited without the
// template's: none is rendered. With mail beside it they are required.
func TestAScheduledSendToTheInboxAloneNeedsNoVariables(t *testing.T) {
	w := inboxGroupWorld(t, true)
	edit := func(task uuid.UUID) string { return "/v1/mail_tasks/" + task.String() + "/schedule" }
	variables := map[string]any{"body_variables": map[string]any{}}
	alone := w.schedule(scheduleListPath, with(w.groupSend("inbox"), variables))
	if status, raw := w.call("yusuf", http.MethodPatch, edit(alone), with(map[string]any{"scheduled_at": at(2 * time.Hour)}, variables), nil); status != fiber.StatusOK {
		t.Fatalf("the edit = %d %s", status, raw)
	}
	w.elapse(alone, 2*time.Hour)
	if fired := w.fire(w.first); fired != 1 || w.detail(alone).InboxWritten == 0 {
		t.Errorf("%d sends fired, it reads %+v", fired, w.detail(alone))
	}
	both := w.schedule(scheduleListPath, w.groupSend("email", "inbox"))
	w.refused("yusuf", http.MethodPatch, edit(both), variables, fiber.StatusBadRequest, "schedule.variables_missing")
}

// A retry of the send's failures queues mail again and writes no item; a test
// mail writes none, whatever it says of channels.
func TestARetryAndATestMailWriteNoInboxItem(t *testing.T) {
	w := inboxGroupWorld(t, true)
	task := w.sendNow(w.groupSend("email", "inbox"))
	w.exec(`UPDATE mail_queue SET status = 'failed', error = 'SMTP 451', failure_class = 'transient', attempts = 5 WHERE task_id = $1 AND recipient_email = 'ayse@example.com'`, task)
	if status, raw := w.call("yusuf", http.MethodPost, "/v1/mail_tasks/"+task.String()+"/retry-failed", map[string]any{}, nil); status != fiber.StatusOK {
		t.Fatalf("retry: %d %s", status, raw)
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1 AND status = 'pending'`, task); n != 1 {
		t.Fatalf("%d rows to go after the retry", n)
	}
	test := map[string]any{"template_id": w.freeBasic.ID, "recipients": []string{yusuf.email}, "channels": []string{"email", "inbox"},
		"inbox": map[string]any{"title": "x"}, "body_variables": w.listSend()["body_variables"]}
	if status, raw := w.call("yusuf", http.MethodPost, "/v1/mail_tasks/test", test, nil); status >= 300 {
		t.Fatalf("test mail: %d %s", status, raw)
	}
	if n := w.count(`SELECT count(*) FROM inbox_items`); n != 3 {
		t.Errorf("%d items, want the send's own 3", n)
	}
}

// An erasure takes the person's items of a send, a send's text that names
// them, and stops a scheduled send whose text does; one under way gets no
// item. Emptying a send's content takes its inbox text.
func TestErasureAndTheContentSweepReachASendsInbox(t *testing.T) {
	w := inboxGroupWorld(t, true)
	ctx := context.Background()
	task := w.sendNow(w.groupSend("email", "inbox"))
	naming := w.groupSend("inbox")
	naming["inbox"] = map[string]any{"title": "Ayşe Kaya anlatıyor"}
	named := w.sendNow(naming)
	waiting := w.schedule(scheduleListPath, naming)
	w.exec(`INSERT INTO recipients (full_name, email) VALUES ('Ayşe Kaya', 'ayse.kaya@example.com')`)
	if _, err := w.store.EraseAccount(ctx, database.AccountErasure{RequestID: uuid.New(), Subject: kutuAyse, Emails: []string{"ayse.kaya@example.com"}}); err != nil {
		t.Fatal(err)
	}
	if got := inboxPeople(t, w.store, task); !slices.Equal(got, []string{kutuMehmet, kutuVeli}) {
		t.Errorf("after the erasure the send's items are of %v", got)
	}
	if n := w.count(`SELECT count(*) FROM inbox_items WHERE title LIKE '%Ayşe Kaya%'`); n != 0 {
		t.Errorf("%d items still name the person", n)
	}
	if detail := w.detail(named); detail.Inbox != nil || detail.InboxWritten != 3 {
		t.Errorf("the send that named the person reads %+v", detail)
	}
	if send := w.read(waiting); send.Status != "fire_failed" || send.error() != "account_erased" {
		t.Errorf("the scheduled send that names the person reads %s (%s)", send.Status, send.error())
	}

	if err := accessgate.BlockErasure(ctx, w.store.Conn, kutuMehmet, accessgate.SourceCoreEvent, time.Now()); err != nil {
		t.Fatal(err)
	}
	next := w.sendNow(w.groupSend("inbox"))
	if got := inboxPeople(t, w.store, next); slices.Contains(got, kutuMehmet) {
		t.Errorf("an account being erased got an item: %v", got)
	}

	w.exec(`UPDATE mail_tasks SET created_at = now() - interval '400 days' WHERE id = $1`, next)
	if _, err := w.store.ClearDueMailContent(ctx, database.ClearDueMailContentParams{RetentionDays: 90, BatchSize: 100}); err != nil {
		t.Fatal(err)
	}
	if detail := w.detail(next); detail.Inbox != nil || detail.InboxCounts == nil {
		t.Errorf("past its retention the send reads %+v", detail)
	}
}

func inboxNews(t *testing.T) (*newsWorld, string) {
	t.Helper()
	w := newNewsWorld(t, true, func(o *handlers.NewsSendOptions) { o.Inbox, o.InboxMetrics = true, &handlers.InboxMetrics{} })
	w.seedTemplate()
	return w, bearer(t, yk, false, announcerRoles...)
}

// newsItems counts the record's items by person, over all its sends.
func (w *newsWorld) newsItems() map[string]int {
	w.t.Helper()
	rows, err := w.store.Conn.Query(context.Background(), `
		SELECT i.user_id::text, count(*) FROM inbox_items i JOIN mail_tasks t ON t.id = i.task_id
		WHERE t.source_ref = 'news:kayitlar' GROUP BY 1`)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	items := map[string]int{}
	for rows.Next() {
		var person string
		var n int
		if err := rows.Scan(&person, &n); err != nil {
			w.t.Fatal(err)
		}
		items[person] = n
	}
	return items
}

// A News send's item carries the record's title, summary and address, goes to
// a person no mail can go to as well, and to nobody twice: not from an extra
// send, nor from a send of the record to another audience.
func TestANewsSendWritesTheRecordToTheInboxOnce(t *testing.T) {
	w, token := inboxNews(t)
	send := newsSend("kayitlar", "members")
	send["channels"] = []string{"email", "inbox"}

	count := w.postTo("/v1/news_sends/count", token, map[string]any{"slug": "kayitlar", "audience": send["audience"], "channels": send["channels"]})
	var counted handlers.NewsSendCount
	if err := json.Unmarshal(count.raw, &counted); err != nil || counted.Inbox == nil || *counted.Inbox != counted.Counts.Total {
		t.Fatalf("the count: %d %s", count.status, count.raw)
	}

	first := w.post(token, send)
	if first.status != fiber.StatusCreated || first.result.Queued != 3 || first.result.InboxCounts == nil || first.result.InboxCounts.Written != 4 {
		t.Fatalf("the send: %d %s", first.status, first.raw)
	}
	if n := w.count(`SELECT count(*) FROM inbox_items WHERE task_id = $1 AND notification_type = 'news.sent' AND title = 'Kayıtlar açıldı'
		AND summary = 'Bahar dönemi' AND link = $2`, first.result.ID, news.SiteURL+"/"); n != 4 {
		t.Errorf("%d of the 4 items carry the record", n)
	}

	// Someone joins, Ayşe's mail failed in passing and no retry takes it back.
	w.joins(newMember("71"))
	w.fails(first.result.ID, "ayse@example.org", "SMTP 451", "transient")
	w.cancels(first.result.ID)
	extra := w.resend(token, first.result.ID)
	if extra.status != fiber.StatusCreated || extra.result.InboxCounts == nil || extra.result.InboxCounts.Written != 1 {
		t.Fatalf("the extra send: %d %s", extra.status, extra.raw)
	}
	w.finish(extra.result.ID)
	if again := w.resend(token, first.result.ID); again.status != fiber.StatusUnprocessableEntity || again.error.Code != "news_send.no_recipients" {
		t.Errorf("a second extra send: %d %s", again.status, again.raw)
	}

	alone := newsSend("kayitlar", "teams", "/UYELER/ARGE/WEBLAB")
	alone["channels"] = []string{"inbox"}
	if got := w.post(token, alone); got.status != fiber.StatusUnprocessableEntity || got.error.Code != "news_send.no_recipients" {
		t.Errorf("the record again, to the inbox of who has it: %d %s", got.status, got.raw)
	}
	items := w.newsItems()
	if len(items) != 5 {
		t.Errorf("items of %v, want 5 people", items)
	}
	for person, n := range items {
		if n != 1 {
			t.Errorf("%s has %d items", person, n)
		}
	}
	w.nobodyTwice()
}

// A News send to the inbox alone reads sent, and its extra send reaches only
// who joined since.
func TestANewsSendToTheInboxAlone(t *testing.T) {
	w, token := inboxNews(t)
	send := newsSend("kayitlar", "members")
	send["channels"], send["inbox"] = []string{"inbox"}, map[string]any{"title": "Kısa başlık"}
	first := w.post(token, send)
	if first.status != fiber.StatusCreated || first.result.Queued != 0 || first.result.InboxCounts.Written != 4 || first.result.Tracking {
		t.Fatalf("the send: %d %s", first.status, first.raw)
	}
	if n := w.count(`SELECT count(*) FROM mail_queue`); n != 0 {
		t.Errorf("%d mails", n)
	}
	var detail handlers.MailTaskDetail
	if status, _ := w.get("/v1/mail_tasks/"+first.result.ID.String(), bearer(t, yk, false, "skynotify:access", "skynotify:mails:read"), &detail); status != fiber.StatusOK || detail.Status != handlers.SendStatusSent {
		t.Errorf("the send reads %d %+v", status, detail)
	}
	if again := w.post(token, send); again.status != fiber.StatusConflict || again.error.Code != "news_send.already_sent" {
		t.Errorf("the same send again: %d %s", again.status, again.raw)
	}
	w.joins(newMember("72"))
	extra := w.resend(token, first.result.ID)
	if extra.status != fiber.StatusCreated || extra.result.InboxCounts.Written != 1 {
		t.Fatalf("the extra send: %d %s", extra.status, extra.raw)
	}
	if n := w.count(`SELECT count(*) FROM inbox_items WHERE title = 'Kısa başlık'`); n != 5 {
		t.Errorf("%d items carry the first send's text", n)
	}
	if again := w.resend(token, first.result.ID); again.status != fiber.StatusUnprocessableEntity {
		t.Errorf("a second extra send: %d %s", again.status, again.raw)
	}

	// A test mail writes no item.
	w.postTo("/v1/news_sends/test", personBearer(t, yk, "yk@example.org", "YK", announcerRoles...), send)
	if n := w.count(`SELECT count(*) FROM inbox_items`); n != 5 {
		t.Errorf("%d items after a test mail", n)
	}
}

// Whom a group leaves out, by channel: a disabled account and an unverified
// address on every one, no address of the mail alone. Every path of a group's
// send goes by it.
func TestAnInboxSendLeavesOutDisabledAndUnverifiedMembers(t *testing.T) {
	w := draftsOf(inboxGroupWorld(t, true), handlers.WithManualInbox(true))
	members := mixedGroup()
	ids := func(members ...*gocloak.User) []string {
		subs := []string{}
		for _, m := range members {
			subs = append(subs, *m.ID)
		}
		slices.Sort(subs)
		return subs
	}
	w.core.set(func(f *routeVerdicts) {
		for _, m := range members {
			f.reasons[*m.ID] = ""
		}
	})
	w.directory.groups[w.group.String()] = members
	reached := ids(members[0], members[1], members[5])
	skipped := handlers.GroupSkipped{Disabled: 2, Unverified: 1}
	me := draftPerson{uuid.NewString(), canSend}

	for name, tc := range map[string]struct {
		channels []string
		mailed   []string
	}{
		"both":            {[]string{"email", "inbox"}, mixedMailed},
		"the inbox alone": {[]string{"inbox"}, nil},
	} {
		status, count := w.countSkips("yusuf", w.groupSend(tc.channels...))
		if status != fiber.StatusOK || count.Recipients != len(tc.mailed) || count.Inbox == nil || *count.Inbox != (mailer.InboxCounts{Written: 3}) ||
			count.GroupSkipped == nil || *count.GroupSkipped != skipped {
			t.Errorf("%s: the count = %d %+v", name, status, count)
		}

		var created groupSkippedAnswer
		if status, raw := w.call("yusuf", http.MethodPost, "/v1/mail_tasks", w.groupSend(tc.channels...), &created); status != fiber.StatusCreated ||
			created.GroupSkipped == nil || *created.GroupSkipped != skipped {
			t.Fatalf("%s: send = %d %s", name, status, raw)
		}
		drafted := w.send(me, w.save(me, w.groupSend(tc.channels...)), "taslak:"+strings.ReplaceAll(name, " ", "-"), 1)
		if drafted.status != fiber.StatusCreated || !strings.Contains(drafted.raw, `"group_skipped":{"disabled":2,"no_email":0,"unverified":1}`) {
			t.Fatalf("%s: the draft's send = %d %s", name, drafted.status, drafted.raw)
		}
		scheduled := w.schedule(scheduleListPath, w.groupSend(tc.channels...))
		w.elapse(scheduled, 11*time.Minute)
		if fired := w.fire(w.first); fired != 1 {
			t.Fatalf("%s: %d sends fired", name, fired)
		}
		for path, task := range map[string]uuid.UUID{"send": created.ID, "draft": drafted.Tasks[0].ID, "schedule": scheduled} {
			if to := w.queuedTo(task); !slices.Equal(to, tc.mailed) {
				t.Errorf("%s, %s: queued to %v, want %v", name, path, to, tc.mailed)
			}
			if got := inboxPeople(t, w.store, task); !slices.Equal(got, reached) {
				t.Errorf("%s, %s: items to %v, want %v", name, path, got, reached)
			}
		}
	}

	// Empty is what is left for the send's channels, not the group.
	sends := w.sends()
	w.directory.groups[w.group.String()] = members[2:5]
	for _, channels := range [][]string{{"email", "inbox"}, {"inbox"}, {"email"}} {
		w.refused("yusuf", http.MethodPost, "/v1/mail_tasks", w.groupSend(channels...), fiber.StatusNotFound, "server.not_found")
	}
	w.want("a draft to nobody", w.send(me, w.save(me, w.groupSend("inbox")), "kimse", 1), 422, "mail_task_draft.audience_unavailable")
	w.directory.groups[w.group.String()] = members[2:]
	w.refused("yusuf", http.MethodPost, "/v1/mail_tasks", w.groupSend("email"), fiber.StatusNotFound, "server.not_found")
	if n := w.sends() - sends; n != 0 {
		t.Errorf("%d sends were made to nobody", n)
	}
	if got := inboxPeople(t, w.store, w.sendNow(w.groupSend("email", "inbox"))); !slices.Equal(got, ids(members[5])) {
		t.Errorf("items to %v, want the member without an address", got)
	}
}
