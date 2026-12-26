package main

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
)

// The inbox among the channels of a send that goes through Mail onayı
// (docs/inbox.md, "Mail onayından geçen gönderim"), on the real stores and
// queue.

// adressiz is a member of WEBLAB without an address: no mail reaches them, an
// inbox item does.
var adressiz = approvalPerson{"20000000-0000-4000-8000-000000000007", "Adressiz Üye", "", nil}

type channelAnswer struct {
	Channels      []string               `json:"channels"`
	Inbox         *mailer.InboxMessage   `json:"inbox"`
	ChannelCounts handlers.ChannelCounts `json:"channel_counts"`
	Tracking      bool                   `json:"tracking"`
	Result        *struct {
		Sent    int64               `json:"sent"`
		Pending int64               `json:"pending"`
		Inbox   *mailer.InboxCounts `json:"inbox"`
	} `json:"result"`
}

// approvalInboxWorld is a team world with the channel on, whose WEBLAB has
// adressiz too and is a Keycloak group elif may submit to.
func approvalInboxWorld(t *testing.T, on bool, metrics *handlers.InboxMetrics) *teamWorld {
	t.Helper()
	w := newTeamWorldWith(t, handlers.MailApprovalOptions{ManualInbox: on, Schedule: true, InboxMetrics: metrics})
	w.directory.groups[teamWeblab.String()] = append(w.directory.groups[teamWeblab.String()], adressiz.user())
	return w
}

func toInbox(send map[string]any, channels ...string) map[string]any {
	return with(send, map[string]any{"channels": channels,
		"inbox": map[string]any{"title": "Buluşma cumaya", "summary": "Saat 18.00", "link": "/events/1"}})
}

func (w *teamWorld) groupRequest(channels ...string) map[string]any {
	return toInbox(with(w.listSend(), with(duyuruFields, map[string]any{"mail_list_id": teamWeblab})), channels...)
}

func (w *teamWorld) channelsOf(id uuid.UUID) channelAnswer {
	w.t.Helper()
	var answer channelAnswer
	if status, raw := w.call("yusuf", fiber.MethodGet, "/v1/mail_approvals/"+id.String(), nil, &answer); status != fiber.StatusOK {
		w.t.Fatalf("get: %d %s", status, raw)
	}
	return answer
}

func (w *teamWorld) count(query string, args ...any) (n int) {
	w.t.Helper()
	if err := w.store.Conn.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		w.t.Fatalf("%s: %v", query, err)
	}
	return n
}

func changeOf(t *testing.T, changes []approvalChange, field string) (before, after string) {
	t.Helper()
	for _, change := range changes {
		if change.Field == field {
			return string(change.Before), string(change.After)
		}
	}
	t.Fatalf("no change of %s in %+v", field, changes)
	return "", ""
}

// The approver sees where a request goes and how many each channel reaches,
// mends the inbox title and approves: the items carry the mended title, the
// edit is in the history and told to the submitter, who turned the category
// off gets neither, and approving again writes nothing.
func TestAnApprovedRequestWritesTheInboxTextTheApproverMended(t *testing.T) {
	metrics := &handlers.InboxMetrics{}
	w := approvalInboxWorld(t, true, metrics)
	w.verdicts.off["club:duyuru"] = []string{mehmet.sub}
	request := w.submit("elif", w.groupRequest("email", "inbox"))
	if n := w.count(`SELECT count(*) FROM inbox_items`); n != 0 {
		t.Fatalf("submitting wrote %d items", n)
	}
	seen := w.channelsOf(request.ID)
	if !slices.Equal(seen.Channels, []string{"email", "inbox"}) || seen.Inbox == nil || seen.Inbox.Title != "Buluşma cumaya" ||
		seen.ChannelCounts.Email == nil || *seen.ChannelCounts.Email != 3 || seen.ChannelCounts.Inbox == nil || *seen.ChannelCounts.Inbox != 4 || seen.Result != nil {
		t.Fatalf("the approver reads %+v", seen)
	}
	if request.RecipientCount == nil || *request.RecipientCount != 4 {
		t.Errorf("recipient_count = %v, want the 4 it reaches", request.RecipientCount)
	}
	for _, notice := range w.mail.of(w.requested.ID) {
		if notice.variables["Channels"] != "E-posta ve uygulama içi kutu" {
			t.Errorf("the approvers' mail says %v", notice.variables["Channels"])
		}
	}

	edit := map[string]any{"inbox": map[string]any{"title": "Buluşma cuma günü", "summary": "Saat 18.00", "link": "/events/1"}}
	status, approved, failure := w.act("fatih", request.ID, "approve", edit)
	if status != fiber.StatusOK || approved.State != "approved" || approved.kinds() != "submitted,edited,approved" {
		t.Fatalf("approve = %d %s %s %+v", status, approved.State, approved.kinds(), failure)
	}
	before, after := changeOf(t, approved.History[1].Changes, "inbox")
	if len(approved.History[1].Changes) != 1 || !strings.Contains(before, "Buluşma cumaya") || !strings.Contains(after, "Buluşma cuma günü") {
		t.Errorf("the edit is recorded as %s → %s", before, after)
	}
	if notices := w.mail.of(w.resolved.ID); len(notices) != 1 || !strings.Contains(notices[0].variables["DecisionNote"].(string), "uygulama içi kutu metni") {
		t.Errorf("the submitter is told %+v", notices)
	}
	want := []string{ayse.sub, lider.sub, adressiz.sub}
	slices.Sort(want)
	if got := inboxPeople(t, w.store, approved.send()); !slices.Equal(got, want) {
		t.Errorf("items to %v, want %v", got, want)
	}
	if n := w.count(`SELECT count(*) FROM inbox_items WHERE title = 'Buluşma cuma günü' AND notification_type = 'operator.send'`); n != 3 {
		t.Errorf("%d of the 3 items carry the mended title", n)
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1`, approved.send()); n != 3 {
		t.Errorf("%d rows, want one for each address", n)
	}
	result := w.channelsOf(request.ID).Result
	if result == nil || result.Inbox == nil || *result.Inbox != (mailer.InboxCounts{Written: 3, Skipped: mailer.InboxSkipped{Preference: 1}}) {
		t.Errorf("result = %+v", result)
	}

	// Again, as after a lost answer: nothing more is sent.
	if status, again, _ := w.act("fatih", request.ID, "approve", nil); status != fiber.StatusOK || !slices.Equal(again.TaskIDs, approved.TaskIDs) {
		t.Errorf("approving again = %d %v", status, again.TaskIDs)
	}
	if n := w.count(`SELECT count(*) FROM inbox_items`); n != 3 {
		t.Errorf("after the repeat %d items", n)
	}
	if text := metrics.Prometheus(); !strings.Contains(text, `skynotify_inbox_items_written_total{source="send"} 3`) {
		t.Errorf("the metric says %s", text)
	}
}

// A rejection writes no item. An edit may take the inbox out or put it in,
// and returned, the submitter's acceptance writes the items.
func TestAnApproverChangesTheChannels(t *testing.T) {
	w := approvalInboxWorld(t, true, nil)
	rejected := w.submit("elif", w.groupRequest("email", "inbox"))
	if status, _, failure := w.act("fatih", rejected.ID, "reject", map[string]any{"reason": "Olmaz"}); status != fiber.StatusOK {
		t.Fatalf("reject = %d %+v", status, failure)
	}

	out := w.submit("elif", w.groupRequest("email", "inbox"))
	status, approved, failure := w.act("fatih", out.ID, "approve", map[string]any{"channels": []string{"email"}})
	if status != fiber.StatusOK {
		t.Fatalf("without the inbox = %d %+v", status, failure)
	}
	if before, after := changeOf(t, approved.History[1].Changes, "channels"); before != `["email", "inbox"]` && before != `["email","inbox"]` || after != `["email"]` {
		t.Errorf("channels changed %s → %s", before, after)
	}
	if seen := w.channelsOf(out.ID); seen.Inbox != nil || seen.ChannelCounts.Inbox != nil || !slices.Equal(seen.Channels, []string{"email"}) {
		t.Errorf("the request reads %+v", seen)
	}
	if n := w.count(`SELECT count(*) FROM inbox_items`); n != 0 {
		t.Fatalf("%d items of a rejected request and one without the inbox", n)
	}
	if n := w.count(`SELECT count(*) FROM mail_tasks WHERE id = $1 AND channels = '{email}'`, approved.send()); n != 1 {
		t.Error("the send still names the inbox")
	}

	added := w.submit("elif", w.groupRequest("email", "inbox"))
	if status, _, failure := w.act("fatih", added.ID, "return", map[string]any{}); status != fiber.StatusBadRequest || failure.Code != "validation.error" {
		t.Errorf("returning nothing = %d %+v", status, failure)
	}
	if status, _, failure := w.act("fatih", added.ID, "return", map[string]any{"channels": []string{"inbox", "email"}}); status != fiber.StatusUnprocessableEntity || failure.Code != "mail_approval.no_edit" {
		t.Errorf("returning the request's own channels = %d %+v", status, failure)
	}
	if status, _, failure := w.act("fatih", added.ID, "return", map[string]any{"channels": []string{"inbox"}}); status != fiber.StatusOK {
		t.Fatalf("return = %d %+v", status, failure)
	}
	status, accepted, failure := w.act("elif", added.ID, "accept", nil)
	if status != fiber.StatusOK {
		t.Fatalf("accept = %d %+v", status, failure)
	}
	if got := inboxPeople(t, w.store, accepted.send()); len(got) != 4 {
		t.Errorf("items to %v", got)
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1`, accepted.send()); n != 0 {
		t.Errorf("%d mails of a request to the inbox alone", n)
	}
	if notices := w.mail.of(w.resolved.ID); !strings.Contains(notices[len(notices)-1].variables["DecisionNote"].(string), "gönderim kanalları") {
		t.Errorf("the submitter is told %v", notices[len(notices)-1].variables["DecisionNote"])
	}
}

// To the inbox alone: the variables are not asked for and there is no
// preview; a mail put back takes them. One that would reach nobody stays
// pending and leaves nothing behind.
func TestARequestToTheInboxAlone(t *testing.T) {
	w := approvalInboxWorld(t, true, nil)
	send := w.groupRequest("inbox")
	delete(send, "body_variables")
	request := w.submit("elif", send)
	if request.Preview != nil {
		t.Error("it has a preview of a mail it does not send")
	}
	if status, _, failure := w.act("fatih", request.ID, "approve", map[string]any{"channels": []string{"email", "inbox"}}); status != fiber.StatusUnprocessableEntity || failure.Code != "mail_approval.required_variables_missing" {
		t.Errorf("a mail without its values = %d %+v", status, failure)
	}
	w.verdicts.off["club:duyuru"] = []string{ayse.sub, mehmet.sub, lider.sub, adressiz.sub}
	if status, _, failure := w.act("fatih", request.ID, "approve", nil); status != fiber.StatusUnprocessableEntity || failure.Code != "send.inbox_no_recipients" {
		t.Errorf("to nobody = %d %+v", status, failure)
	}
	if _, after := w.get("fatih", request.ID); after.State != "pending" || len(after.TaskIDs) != 0 || w.count(`SELECT count(*) FROM mail_tasks WHERE 'inbox' = ANY (channels)`) != 0 {
		t.Errorf("after the refusal: %s %v", after.State, after.TaskIDs)
	}
	w.verdicts.off["club:duyuru"] = nil
	status, approved, failure := w.act("fatih", request.ID, "approve", nil)
	if status != fiber.StatusOK {
		t.Fatalf("approve = %d %+v", status, failure)
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1`, approved.send()); n != 0 || len(inboxPeople(t, w.store, approved.send())) != 4 {
		t.Errorf("%d mails, items to %v", n, inboxPeople(t, w.store, approved.send()))
	}
	notices := w.mail.of(w.resolved.ID)
	if last := notices[len(notices)-1].variables; last["Channels"] != "Uygulama içi kutu" || last["RecipientCount"] != "4" {
		t.Errorf("the submitter is told %v", last)
	}
}

// Team mail, the free announcement of a Leader without any role: each person
// gets one item whatever Teams they are in, from the Team whose category they
// did not turn off.
func TestTeamMailWritesOneInboxItemAPerson(t *testing.T) {
	w := approvalInboxWorld(t, true, nil)
	w.verdicts.off[teamDuyuru(teamAlgolab)] = []string{ayse.sub}
	w.verdicts.off[teamDuyuru(teamWeblab)] = []string{mehmet.sub}
	status, request, failure := w.submitAs("lider", toInbox(w.teamSend(teamWeblab, teamAlgolab), "email", "inbox"))
	if status != fiber.StatusCreated {
		t.Fatalf("submit = %d %+v", status, failure)
	}
	if seen := w.channelsOf(request.ID); *seen.ChannelCounts.Email != 4 || *seen.ChannelCounts.Inbox != 5 {
		t.Errorf("channel_counts = %+v", seen.ChannelCounts)
	}
	status, approved, failure := w.act("yusuf", request.ID, "approve", nil)
	if status != fiber.StatusOK || len(approved.TaskIDs) != 2 {
		t.Fatalf("approve = %d %v %+v", status, approved.TaskIDs, failure)
	}
	if got := inboxPeople(t, w.store, approved.TaskIDs[0]); !slices.Equal(got, []string{zeynep.sub}) {
		t.Errorf("ALGOLAB's items to %v", got)
	}
	want := []string{ayse.sub, lider.sub, adressiz.sub}
	slices.Sort(want)
	if got := inboxPeople(t, w.store, approved.TaskIDs[1]); !slices.Equal(got, want) {
		t.Errorf("WEBLAB's items to %v, want %v", got, want)
	}
	if result := w.channelsOf(request.ID).Result; result == nil || result.Inbox == nil || result.Inbox.Written != 4 || result.Inbox.Skipped.Preference != 1 {
		t.Errorf("result = %+v", result)
	}
}

func teamDuyuru(id uuid.UUID) string { return "team:" + id.String() + ":duyuru" }

// Where there are no accounts, or with the channel off, a request naming the
// inbox is refused. One submitted before it was turned off does not go out as
// mail alone: the approver takes the inbox out first.
func TestWhichRequestsHaveNoInboxChannel(t *testing.T) {
	w := approvalInboxWorld(t, true, nil)
	for name, tc := range map[string]struct {
		send map[string]any
		code string
	}{
		"an internal list": {toInbox(with(w.listSend(), duyuruFields), "email", "inbox"), "send.inbox_needs_accounts"},
		"people": {toInbox(with(duyuruFields, map[string]any{"template_id": w.freeBasic.ID, "body_variables": w.listSend()["body_variables"],
			"recipients": []map[string]any{{"email": "ayse@example.com", "full_name": "Ayşe"}}}), "email", "inbox"), "send.inbox_needs_accounts"},
		"no title":            {with(w.groupRequest("inbox"), map[string]any{"inbox": nil}), "send.inbox_invalid"},
		"an unknown channel":  {w.groupRequest("sms"), "send.channels_invalid"},
		"text and no channel": {with(w.groupRequest("email"), nil), "send.inbox_unused"},
	} {
		if status, _, failure := w.submitAs("elif", tc.send); status != fiber.StatusBadRequest || failure.Code != tc.code {
			t.Errorf("%s = %d %s, want %s", name, status, failure.Code, tc.code)
		}
	}
	// Putting the inbox in is held to the same.
	list := w.submit("elif", with(w.listSend(), duyuruFields))
	put := map[string]any{"channels": []string{"email", "inbox"}, "inbox": map[string]any{"title": "x"}}
	if status, _, failure := w.act("fatih", list.ID, "approve", put); status != fiber.StatusBadRequest || failure.Code != "send.inbox_needs_accounts" {
		t.Errorf("a list's request put to the inbox = %d %+v", status, failure)
	}

	request := w.submit("elif", w.groupRequest("email", "inbox"))
	off := handlers.NewMailApprovalHandler(w.store, w.mail, w.directory, handlers.MailApprovalOptions{ClientID: "skynotify", Now: w.now, Teams: w.leaders})
	w.app = teamApp(t, off, w.leaders)
	if status, _, failure := w.submitAs("elif", w.groupRequest("email", "inbox")); status != fiber.StatusBadRequest || failure.Code != "send.inbox_not_enabled" {
		t.Errorf("off, a submission = %d %+v", status, failure)
	}
	if status, _, failure := w.act("fatih", request.ID, "approve", nil); status != fiber.StatusConflict || failure.Code != "send.inbox_not_enabled" {
		t.Errorf("off, the approval = %d %+v", status, failure)
	}
	if _, after := w.get("fatih", request.ID); after.State != "pending" {
		t.Errorf("after the refusal: %s", after.State)
	}
	if status, approved, failure := w.act("fatih", request.ID, "approve", map[string]any{"channels": []string{"email"}}); status != fiber.StatusOK || len(approved.TaskIDs) != 1 {
		t.Errorf("without the inbox = %d %+v", status, failure)
	}
	if n := w.count(`SELECT count(*) FROM inbox_items`); n != 0 {
		t.Errorf("%d items", n)
	}
}

// A text an account erasure emptied is not sent; the approver writes it
// again. A resubmission changes the channels, and the history says so.
func TestARequestsInboxTextIsWrittenAgain(t *testing.T) {
	w := approvalInboxWorld(t, true, nil)
	request := w.submit("elif", w.groupRequest("email", "inbox"))
	if _, err := w.store.Conn.Exec(context.Background(), `UPDATE mail_approvals SET inbox = NULL WHERE id = $1`, request.ID); err != nil {
		t.Fatal(err)
	}
	if status, _, failure := w.act("fatih", request.ID, "approve", nil); status != fiber.StatusBadRequest || failure.Code != "send.inbox_invalid" || failure.Params["reason"] != "empty" {
		t.Errorf("without its text = %d %+v", status, failure)
	}
	if status, _, failure := w.act("fatih", request.ID, "approve", map[string]any{"inbox": map[string]any{"title": "Buluşma"}}); status != fiber.StatusOK {
		t.Errorf("with a new text = %d %+v", status, failure)
	}

	again := w.submit("elif", with(w.listSend(), with(duyuruFields, map[string]any{"mail_list_id": teamWeblab})))
	if status, _, failure := w.act("fatih", again.ID, "reject", map[string]any{"reason": "Kutuya da gitsin"}); status != fiber.StatusOK {
		t.Fatalf("reject = %d %+v", status, failure)
	}
	status, resubmitted, failure := w.act("elif", again.ID, "resubmit", w.groupRequest("email", "inbox"))
	if status != fiber.StatusOK {
		t.Fatalf("resubmit = %d %+v", status, failure)
	}
	changes := resubmitted.History[len(resubmitted.History)-1].Changes
	if len(changes) != 2 {
		t.Errorf("changes = %+v", changes)
	}
	changeOf(t, changes, "channels")
	if before, _ := changeOf(t, changes, "inbox"); before != "null" {
		t.Errorf("the text before = %s", before)
	}
	if seen := w.channelsOf(again.ID); seen.Inbox == nil || !slices.Equal(seen.Channels, []string{"email", "inbox"}) {
		t.Errorf("it reads %+v", seen)
	}
}

// Two approvers approving a request to the inbox at once send it once: whoever
// comes second is told someone else is on it, and each person has one item.
func TestTwoApproversAtOnceWriteEachInboxItemOnce(t *testing.T) {
	w := approvalInboxWorld(t, true, nil)
	request := w.submit("elif", w.groupRequest("email", "inbox"))
	w.mail.gate = make(chan struct{})
	w.mail.entered = make(chan struct{}, 2)

	type result struct {
		status int
		code   string
	}
	results := make(chan result, 2)
	for _, who := range []string{"fatih", "yusuf"} {
		go func() {
			status, _, failure := w.act(who, request.ID, "approve", nil)
			results <- result{status, failure.Code}
		}()
	}
	select {
	case <-w.mail.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("no approval reached the mailer")
	}
	if first := <-results; first.status != fiber.StatusConflict || first.code != "mail_approval.busy" {
		t.Fatalf("the approval that came second = %+v, want 409 mail_approval.busy", first)
	}
	close(w.mail.gate)
	if second := <-results; second.status != fiber.StatusOK {
		t.Fatalf("the approval that came first = %+v", second)
	}

	_, after := w.get("elif", request.ID)
	if after.kinds() != "submitted,approved" || len(after.TaskIDs) != 1 {
		t.Fatalf("after two approvals: %s %v", after.kinds(), after.TaskIDs)
	}
	if got := inboxPeople(t, w.store, after.send()); len(got) != 4 || w.count(`SELECT count(*) FROM inbox_items`) != 4 {
		t.Errorf("items to %v, %d in all; want one for each of the 4", got, w.count(`SELECT count(*) FROM inbox_items`))
	}
}

// What an approval asks before it takes the request's lock answers for the
// request as it was read. Rejected and resubmitted in between with another
// category or other channels, the request is not sent on those answers: the
// approver reads it again.
func TestARequestResubmittedWhileItIsApprovedIsNotSent(t *testing.T) {
	for name, resubmitted := range map[string]func(w *teamWorld) map[string]any{
		"another category": func(w *teamWorld) map[string]any {
			return with(w.groupRequest("email", "inbox"), map[string]any{"category": "club:haber"})
		},
		"the inbox alone": func(w *teamWorld) map[string]any { return w.groupRequest("inbox") },
		"the mail alone": func(w *teamWorld) map[string]any {
			send := w.groupRequest("email")
			delete(send, "inbox")
			return send
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := approvalInboxWorld(t, true, nil)
			// Mehmet turned club:haber off, which nobody asks about here.
			w.verdicts.off["club:haber"] = []string{mehmet.sub}
			request := w.submit("elif", w.groupRequest("email", "inbox"))
			w.verdicts.asked = func() {
				if status, _, failure := w.act("yusuf", request.ID, "reject", map[string]any{"reason": "Yanlış"}); status != fiber.StatusOK {
					t.Errorf("reject = %d %+v", status, failure)
				}
				if status, _, failure := w.act("elif", request.ID, "resubmit", resubmitted(w)); status != fiber.StatusOK {
					t.Errorf("resubmit = %d %+v", status, failure)
				}
			}
			if status, _, failure := w.act("fatih", request.ID, "approve", nil); status != fiber.StatusConflict || failure.Code != "mail_approval.changed" {
				t.Fatalf("approve = %d %+v, want 409 mail_approval.changed", status, failure)
			}
			if _, after := w.get("fatih", request.ID); after.State != "pending" || len(after.TaskIDs) != 0 {
				t.Errorf("after the refusal: %s %v", after.State, after.TaskIDs)
			}
			if n := w.count(`SELECT count(*) FROM inbox_items`); n != 0 {
				t.Errorf("%d items", n)
			}
			// Read again, it goes out as it is now.
			if status, _, failure := w.act("fatih", request.ID, "approve", nil); status != fiber.StatusOK {
				t.Errorf("approving it again = %d %+v", status, failure)
			}
		})
	}
}

// Promotional content has no inbox channel: its consent is checked as each
// mail goes out. Neither the submitter nor the approver puts it there.
func TestAPromotionalRequestHasNoInboxChannel(t *testing.T) {
	w := approvalInboxWorld(t, true, nil)
	w.mail.Transactional = mailer.NewMailer(w.store, mailer.SMTPConfig{}, mailer.SenderOn, purposesOn(),
		mailer.WithConsentGate(mailer.ConsentGate{Promotional: true}))
	promotional := map[string]any{"commercial_content_absent": false}
	for _, channels := range [][]string{{"email", "inbox"}, {"inbox"}} {
		if status, _, failure := w.submitAs("elif", with(w.groupRequest(channels...), promotional)); status != fiber.StatusBadRequest || failure.Code != "send.inbox_promotional" {
			t.Errorf("submitted to %v = %d %+v, want 400 send.inbox_promotional", channels, status, failure)
		}
	}

	send := with(w.groupRequest("email"), promotional)
	delete(send, "inbox")
	request := w.submit("elif", send)
	put := map[string]any{"channels": []string{"email", "inbox"}, "inbox": map[string]any{"title": "İndirim"}}
	for _, action := range []string{"approve", "return"} {
		if status, _, failure := w.act("fatih", request.ID, action, put); status != fiber.StatusBadRequest || failure.Code != "send.inbox_promotional" {
			t.Errorf("%s putting the inbox in = %d %+v, want 400 send.inbox_promotional", action, status, failure)
		}
	}
	if _, after := w.get("fatih", request.ID); after.State != "pending" || len(after.TaskIDs) != 0 {
		t.Errorf("after the refusals: %s %v", after.State, after.TaskIDs)
	}
}

// The channel turned off while a request is with its submitter: accepting it
// is refused rather than sent as mail alone, and it stays returned until they
// decline it.
func TestTheInboxTurnedOffWhileARequestIsReturned(t *testing.T) {
	w := approvalInboxWorld(t, true, nil)
	request := w.submit("elif", w.groupRequest("email", "inbox"))
	edit := map[string]any{"inbox": map[string]any{"title": "Buluşma cuma günü"}}
	if status, _, failure := w.act("fatih", request.ID, "return", edit); status != fiber.StatusOK {
		t.Fatalf("return = %d %+v", status, failure)
	}
	off := handlers.NewMailApprovalHandler(w.store, w.mail, w.directory, handlers.MailApprovalOptions{ClientID: "skynotify", Now: w.now, Teams: w.leaders})
	w.app = teamApp(t, off, w.leaders)
	if status, _, failure := w.act("elif", request.ID, "accept", nil); status != fiber.StatusConflict || failure.Code != "send.inbox_not_enabled" {
		t.Errorf("off, the acceptance = %d %+v, want 409 send.inbox_not_enabled", status, failure)
	}
	if _, after := w.get("elif", request.ID); after.State != "returned" || len(after.TaskIDs) != 0 {
		t.Errorf("after the refusal: %s %v", after.State, after.TaskIDs)
	}
	if n := w.count(`SELECT count(*) FROM inbox_items`); n != 0 {
		t.Errorf("%d items", n)
	}
	if status, declined, failure := w.act("elif", request.ID, "decline", nil); status != fiber.StatusOK || declined.State != "declined" {
		t.Errorf("decline = %d %+v", status, failure)
	}
}

// A request to the inbox alone keeps that tracking was asked for, resubmitted
// too: the mail an approver puts in is tracked, and without one nothing is.
func TestARequestToTheInboxAloneKeepsItsTracking(t *testing.T) {
	w, _ := trackedWorld(t, true)
	w.serve(handlers.MailApprovalOptions{ManualInbox: true})
	send := with(w.listSend(), map[string]any{"mail_list_id": w.group, "tracking": true, "channels": []string{"inbox"},
		"inbox": map[string]any{"title": "Buluşma cumaya"}})
	submitted := func() uuid.UUID {
		t.Helper()
		var answer struct {
			ID       uuid.UUID `json:"id"`
			Tracking bool      `json:"tracking"`
		}
		if status, raw := w.call("elif", fiber.MethodPost, "/v1/mail_approvals", send, &answer); status != fiber.StatusCreated || !answer.Tracking {
			t.Fatalf("submit = %d %s, want tracking kept", status, raw)
		}
		return answer.ID
	}
	both := map[string]any{"channels": []string{"email", "inbox"}}

	id := submitted()
	if status, _, failure := w.act("fatih", id, "reject", map[string]any{"reason": "Olmaz"}); status != fiber.StatusOK {
		t.Fatalf("reject = %d %+v", status, failure)
	}
	if status, _, failure := w.act("elif", id, "resubmit", send); status != fiber.StatusOK {
		t.Fatalf("resubmit = %d %+v", status, failure)
	}
	for name, id := range map[string]uuid.UUID{"submitted": submitted(), "resubmitted": id} {
		status, approved, failure := w.act("fatih", id, "approve", both)
		if status != fiber.StatusOK {
			t.Fatalf("%s: with the mail = %d %+v", name, status, failure)
		}
		if requested, rows := w.trackingOf(approved.send()); !requested || len(rows) != 2 {
			t.Errorf("%s: with the mail tracking_requested %v, rows %+v; want it tracked", name, requested, rows)
		}
	}

	status, approved, failure := w.act("fatih", submitted(), "approve", nil)
	if status != fiber.StatusOK {
		t.Fatalf("to the inbox alone = %d %+v", status, failure)
	}
	if requested, rows := w.trackingOf(approved.send()); requested || len(rows) != 0 {
		t.Errorf("to the inbox alone tracking_requested %v, rows %+v", requested, rows)
	}
}

// In a Team of two why the other one got no item is their own preference: the
// Leader reads that one got none, an approver why.
func TestALeaderIsNotToldWhyOneOfTwoGotNoInboxItem(t *testing.T) {
	w := approvalInboxWorld(t, true, nil)
	w.verdicts.off["team:"+teamAlgolab.String()+":duyuru"] = []string{zeynep.sub}
	status, request, failure := w.submitAs("lider", toInbox(w.teamSend(teamAlgolab), "email", "inbox"))
	if status >= 300 {
		t.Fatalf("submit = %d %+v", status, failure)
	}
	if status, _, failure := w.act("yusuf", request.ID, "approve", nil); status != fiber.StatusOK {
		t.Fatalf("approve = %d %+v", status, failure)
	}
	for who, want := range map[string]string{
		"lider": `{"written":1,"skipped":{"no_account":null,"preference":null,"no_consent":null,"disabled":null,"already_received":null,"reason_withheld":1}}`,
		"yusuf": `{"written":1,"skipped":{"no_account":0,"preference":1,"no_consent":0,"disabled":0,"already_received":0,"reason_withheld":0}}`,
	} {
		var answer struct {
			Result struct {
				Inbox json.RawMessage `json:"inbox"`
			} `json:"result"`
		}
		if status, raw := w.call(who, fiber.MethodGet, "/v1/mail_approvals/"+request.ID.String(), nil, &answer); status != fiber.StatusOK {
			t.Fatalf("%s: %d %s", who, status, raw)
		}
		if string(answer.Result.Inbox) != want {
			t.Errorf("%s reads %s, want %s", who, answer.Result.Inbox, want)
		}
	}
}
