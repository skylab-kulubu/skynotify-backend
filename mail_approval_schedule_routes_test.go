package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Nerzal/gocloak/v13"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/teams"
)

// Mail onayı requests that go out at a time (docs/zamanlanmis-gonderim.md,
// "Mail onayı"), on the real stores and queue. Time passes by the handlers'
// clock (advance).

// firingKeycloak is Keycloak as the process that sends a due request asks it.
type firingKeycloak struct {
	*approverDirectory
	down     bool
	disabled map[string]bool
}

func (k *firingKeycloak) GetUser(_ context.Context, id string) (*gocloak.User, error) {
	if k.down {
		return nil, errors.New("keycloak answered 503")
	}
	for _, people := range []map[string]approvalPerson{approvalPeople, teamPeople} {
		for _, person := range people {
			if person.sub == id {
				user := person.user()
				user.Enabled, user.EmailVerified = gocloak.BoolP(!k.disabled[id]), gocloak.BoolP(true)
				return user, nil
			}
		}
	}
	return nil, nil
}

type approvalTimeWorld struct {
	*teamWorld
	kc            *firingKeycloak
	failed        database.Template
	first, second handlers.MailApprovalHandler
}

func newApprovalTimeWorld(t *testing.T) *approvalTimeWorld {
	t.Helper()
	w := &approvalTimeWorld{teamWorld: approvalInboxWorld(t, true, nil)}
	w.kc = &firingKeycloak{approverDirectory: w.directory, disabled: map[string]bool{}}
	w.failed = w.seedTemplate("mail.schedule-failed", "Zamanlanmış gönderim yapılamadı", "Zamanladığın gönderim yapılamadı",
		`<p>{{.TemplateName}} {{.Reason}} {{.ReasonText}} {{.SendUrl}}</p>`, "{{.ReasonText}}", `[]`)
	w.first, w.second = w.process(), w.process()
	return w
}

// process is another SkyNotify process on the same database.
func (w *approvalTimeWorld) process() handlers.MailApprovalHandler { return w.processWith(true) }

func (w *approvalTimeWorld) processWith(schedule bool) handlers.MailApprovalHandler {
	return handlers.NewMailApprovalHandler(w.store, w.mail, w.kc, handlers.MailApprovalOptions{ClientID: "skynotify",
		UIURL: "https://notify.yildizskylab.com/", Now: w.now, Teams: w.leaders, ManualInbox: true, Schedule: schedule})
}

func (w *approvalTimeWorld) fire() int {
	w.t.Helper()
	fired, err := w.first.FireScheduled(context.Background())
	if err != nil {
		w.t.Fatal(err)
	}
	return fired
}

// in is the time d after the clock's, with Istanbul's offset.
func (w *approvalTimeWorld) in(d time.Duration) string {
	return w.now().Add(d).In(time.FixedZone("Europe/Istanbul", 3*60*60)).Format(time.RFC3339)
}

func (w *approvalTimeWorld) timed(send map[string]any, d time.Duration) map[string]any {
	return with(send, map[string]any{"scheduled_at": w.in(d)})
}

// mailRequest is a request to WEBLAB by mail alone.
func (w *approvalTimeWorld) mailRequest() map[string]any {
	return with(w.listSend(), with(duyuruFields, map[string]any{"mail_list_id": teamWeblab}))
}

// approved is elif's request to WEBLAB, by both channels, approved to go out d
// from now.
func (w *approvalTimeWorld) approved(d time.Duration) approvalAnswer {
	w.t.Helper()
	request := w.submit("elif", w.timed(w.groupRequest("email", "inbox"), d))
	return w.approve(request.ID, nil)
}

func (w *approvalTimeWorld) approve(id uuid.UUID, body any) approvalAnswer {
	w.t.Helper()
	status, answer, failure := w.act("yusuf", id, "approve", body)
	if status != fiber.StatusOK || answer.State != "approved" {
		w.t.Fatalf("approve = %d %s %+v", status, answer.State, failure)
	}
	return answer
}

func (w *approvalTimeWorld) refused(who string, id uuid.UUID, action string, body any, want int, code string) {
	w.t.Helper()
	if status, _, failure := w.act(who, id, action, body); status != want || failure.Code != code {
		w.t.Errorf("%s by %s = %d %s, want %d %s", action, who, status, failure.Code, want, code)
	}
}

// reschedule is PATCH …/schedule.
func (w *approvalTimeWorld) reschedule(who string, id uuid.UUID, body any) (int, apiError) {
	w.t.Helper()
	var failure apiError
	status, raw := w.call(who, fiber.MethodPatch, "/v1/mail_approvals/"+id.String()+"/schedule", body, nil)
	if status >= 300 {
		_ = json.Unmarshal(raw, &failure)
	}
	return status, failure
}

// scheduleOf is a request's schedule, as "state" or "state/error".
func (w *approvalTimeWorld) scheduleOf(id uuid.UUID) string {
	w.t.Helper()
	schedule := w.schedule(id)
	switch {
	case schedule == nil:
		return ""
	case schedule.Error != nil:
		return schedule.State + "/" + *schedule.Error
	}
	return schedule.State
}

func (w *approvalTimeWorld) schedule(id uuid.UUID) *handlers.MailApprovalSchedule {
	w.t.Helper()
	var answer struct {
		Schedule *handlers.MailApprovalSchedule `json:"schedule"`
	}
	if status, raw := w.call("yusuf", fiber.MethodGet, "/v1/mail_approvals/"+id.String(), nil, &answer); status != fiber.StatusOK {
		w.t.Fatalf("get: %d %s", status, raw)
	}
	return answer.Schedule
}

func (w *approvalTimeWorld) exec(query string, args ...any) {
	w.t.Helper()
	if _, err := w.store.Conn.Exec(context.Background(), query, args...); err != nil {
		w.t.Fatal(err)
	}
}

// want holds a request to a state, its schedule and its history.
func (w *approvalTimeWorld) want(when string, id uuid.UUID, state, schedule, kinds string) approvalAnswer {
	w.t.Helper()
	_, answer := w.get("yusuf", id)
	if got := w.scheduleOf(id); answer.State != state || got != schedule || answer.kinds() != kinds {
		w.t.Errorf("%s: %s, schedule %q, history %s; want %s, %q, %s", when, answer.State, got, answer.kinds(), state, schedule, kinds)
	}
	return answer
}

func (w *approvalTimeWorld) nothingSent(when string) {
	w.t.Helper()
	if tasks, items := w.count(`SELECT count(*) FROM mail_approval_tasks`), w.count(`SELECT count(*) FROM inbox_items WHERE task_id IS NOT NULL`); tasks != 0 || items != 0 {
		w.t.Errorf("%s: %d sends and %d inbox items, want none", when, tasks, items)
	}
}

// failures are the reasons of the failure notices mailed.
func (w *approvalTimeWorld) failures() []string {
	var out []string
	for _, notice := range w.mail.of(w.failed.ID) {
		out = append(out, notice.variables["Reason"].(string))
	}
	return out
}

// A request submitted with a time and approved sends nothing until then, and
// once at it, though two processes try at the same moment again and again: one
// mail and one inbox item a person.
func TestAScheduledRequestGoesOutOnceAtItsTime(t *testing.T) {
	w := newApprovalTimeWorld(t)
	request := w.submit("elif", w.timed(w.groupRequest("email", "inbox"), 24*time.Hour))
	w.want("submitted", request.ID, "pending", "proposed", "submitted")
	for _, notice := range w.mail.of(w.requested.ID) {
		if notice.variables["ScheduledAt"] != "24.09.2026 13:00" {
			t.Errorf("the approvers are told %v", notice.variables["ScheduledAt"])
		}
	}

	approved := w.approve(request.ID, nil)
	if len(approved.TaskIDs) != 0 {
		t.Fatalf("approving sent %v", approved.TaskIDs)
	}
	w.nothingSent("approved")
	notices := w.mail.of(w.resolved.ID)
	if len(notices) != 1 || !strings.Contains(notices[0].variables["DecisionNote"].(string), "24.09.2026 13:00") {
		t.Errorf("the submitter is told %+v", notices)
	}
	w.approve(request.ID, nil)
	w.want("approved again", request.ID, "approved", "scheduled", "submitted,approved")

	w.advance(24*time.Hour - time.Minute)
	if n := w.fire(); n != 0 {
		t.Fatalf("%d went out before the time", n)
	}
	w.advance(time.Minute)
	var wg sync.WaitGroup
	var mu sync.Mutex
	fired := 0
	for range 4 {
		for _, process := range []handlers.MailApprovalHandler{w.first, w.second} {
			wg.Go(func() {
				n, err := process.FireScheduled(context.Background())
				mu.Lock()
				defer mu.Unlock()
				fired += n
				if err != nil {
					t.Error(err)
				}
			})
		}
	}
	wg.Wait()
	if fired != 1 {
		t.Errorf("the processes count %d sent, want 1", fired)
	}
	answer := w.want("sent", request.ID, "approved", "fired", "submitted,approved,sent")
	if len(answer.TaskIDs) != 1 || w.count(`SELECT count(*) FROM mail_approval_tasks`) != 1 {
		t.Fatalf("task_ids = %v", answer.TaskIDs)
	}
	if last := answer.History[2]; last.Actor != nil || last.TaskID == nil || *last.TaskID != answer.TaskIDs[0] {
		t.Errorf("the send is recorded as %+v", last)
	}
	if mails, items := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1`, answer.TaskIDs[0]),
		w.count(`SELECT count(*) FROM inbox_items WHERE task_id = $1`, answer.TaskIDs[0]); mails != 3 || items != 4 {
		t.Errorf("%d mails and %d items, want 3 and 4", mails, items)
	}
	if n := w.count(`SELECT count(*) FROM mail_engine_events WHERE kind = 'schedule_fired'`); n != 1 {
		t.Errorf("the engine counts %d", n)
	}
	w.approve(request.ID, nil)
	if n := w.fire(); n != 0 || w.count(`SELECT count(*) FROM inbox_items WHERE task_id IS NOT NULL`) != 4 {
		t.Error("it went out again")
	}
}

// An approver gives a request another time, or sends it at once, as they
// approve it and after; the submitter does not. A time is held to the rules of
// a direct send's.
func TestAnApproverChangesWhenARequestGoesOut(t *testing.T) {
	w := newApprovalTimeWorld(t)
	send := w.groupRequest("email", "inbox")
	for d, code := range map[time.Duration]string{time.Minute: "schedule.too_soon", 31 * 24 * time.Hour: "schedule.too_far"} {
		var failure apiError
		if status, raw := w.call("elif", fiber.MethodPost, "/v1/mail_approvals", w.timed(send, d), &failure); status != fiber.StatusBadRequest || failure.Code != code {
			t.Errorf("%s ahead = %d %s, want 400 %s", d, status, raw, code)
		}
	}

	request := w.submit("elif", w.timed(send, 24*time.Hour))
	w.refused("yusuf", request.ID, "approve", map[string]any{"scheduled_at": w.in(time.Hour), "send_now": true}, 400, "validation.error")
	w.refused("yusuf", request.ID, "approve", map[string]any{"scheduled_at": w.in(time.Minute)}, 400, "schedule.too_soon")
	approved := w.approve(request.ID, map[string]any{"scheduled_at": w.in(2 * time.Hour)})
	if approved.kinds() != "submitted,edited,approved" {
		t.Fatalf("history = %s", approved.kinds())
	}
	if before, after := changeOf(t, approved.History[1].Changes, "schedule"); before != `"2026-09-24T10:00:00Z"` || after != `"2026-09-23T12:00:00Z"` {
		t.Errorf("the edit is recorded as %s → %s", before, after)
	}
	if notices := w.mail.of(w.resolved.ID); len(notices) != 1 || !strings.Contains(notices[0].variables["DecisionNote"].(string), "gönderim zamanı") {
		t.Errorf("the submitter is told %+v", notices)
	}

	if status, _ := w.reschedule("elif", request.ID, map[string]any{"send_now": true}); status != fiber.StatusForbidden {
		t.Errorf("the submitter reschedules = %d", status)
	}
	if status, failure := w.reschedule("yusuf", request.ID, map[string]any{}); status != 400 || failure.Code != "validation.error" {
		t.Errorf("no time = %d %s", status, failure.Code)
	}
	if status, failure := w.reschedule("yusuf", request.ID, map[string]any{"scheduled_at": w.in(5 * time.Hour)}); status != 200 {
		t.Fatalf("reschedule = %d %s", status, failure.Code)
	}
	w.advance(3 * time.Hour)
	if n := w.fire(); n != 0 {
		t.Fatal("it went out at the time it had before")
	}
	if status, failure := w.reschedule("yusuf", request.ID, map[string]any{"send_now": true}); status != 200 {
		t.Fatalf("send now = %d %s", status, failure.Code)
	}
	if n := w.fire(); n != 1 {
		t.Fatalf("sent now: %d went out", n)
	}
	w.want("sent", request.ID, "approved", "fired", "submitted,edited,approved,edited,edited,sent")
	if status, failure := w.reschedule("yusuf", request.ID, map[string]any{"send_now": true}); status != 409 || failure.Code != "mail_approval.state_conflict" {
		t.Errorf("rescheduling a sent one = %d %s", status, failure.Code)
	}

	// At once as it is approved; and one submitted without a time, later.
	atOnce := w.submit("elif", w.timed(send, 24*time.Hour))
	if answer := w.approve(atOnce.ID, map[string]any{"send_now": true}); len(answer.TaskIDs) != 1 || w.scheduleOf(atOnce.ID) != "" {
		t.Errorf("send_now: %v, schedule %q", answer.TaskIDs, w.scheduleOf(atOnce.ID))
	}
	later := w.submit("elif", send)
	if answer := w.approve(later.ID, map[string]any{"scheduled_at": w.in(time.Hour)}); len(answer.TaskIDs) != 0 || w.scheduleOf(later.ID) != "scheduled" {
		t.Errorf("approved for later: %v, schedule %q", answer.TaskIDs, w.scheduleOf(later.ID))
	}
}

// A request whose time comes unapproved goes nowhere, and its submitter is
// told once. It can still be approved, with another time or to go at once.
func TestATimeThatPassesUnapprovedSendsNothing(t *testing.T) {
	w := newApprovalTimeWorld(t)
	request := w.submit("elif", w.timed(w.groupRequest("email", "inbox"), time.Hour))
	returned := w.submit("elif", w.timed(w.mailRequest(), time.Hour))
	if status, _, failure := w.act("yusuf", returned.ID, "return", map[string]any{"body_variables": map[string]any{
		"Subject": "Yeni konu", "Heading": "x", "BodyHtml": "<p>x</p>"}}); status != 200 {
		t.Fatalf("return = %d %+v", status, failure)
	}
	w.advance(2 * time.Hour)
	w.refused("yusuf", request.ID, "approve", nil, 409, "mail_approval.schedule_passed")
	w.refused("elif", returned.ID, "accept", nil, 409, "mail_approval.schedule_passed")
	for range 2 {
		if n := w.fire(); n != 0 {
			t.Fatalf("%d went out unapproved", n)
		}
	}
	w.nothingSent("the time passed")
	w.want("missed", request.ID, "pending", "fire_failed/approval_missing", "submitted,schedule_failed")
	w.want("missed", returned.ID, "returned", "fire_failed/approval_missing", "submitted,edited,returned,schedule_failed")
	if got := w.failures(); !slices.Equal(got, []string{"approval_missing", "approval_missing"}) {
		t.Errorf("notices %v, want one for each request", got)
	}
	w.refused("yusuf", request.ID, "approve", nil, 409, "mail_approval.schedule_passed")
	w.approve(request.ID, map[string]any{"scheduled_at": w.in(time.Hour)})
	w.advance(time.Hour)
	if n := w.fire(); n != 1 {
		t.Errorf("approved with another time: %d went out", n)
	}
}

// Only what was approved goes out: a request that differs when it is due, by
// whatever hand, waits for an approval again and the approvers are told.
func TestAnUnapprovedVersionNeverGoesOut(t *testing.T) {
	w := newApprovalTimeWorld(t)
	for name, change := range map[string]string{
		"the values":    `UPDATE mail_approvals SET body_variables = jsonb_set(body_variables, '{Subject}', '"Başka konu"') WHERE id = $1`,
		"the inbox":     `UPDATE mail_approvals SET inbox = jsonb_set(inbox, '{title}', '"Başka başlık"') WHERE id = $1`,
		"the channels":  `UPDATE mail_approvals SET channels = '{email}', inbox = NULL WHERE id = $1`,
		"the audience":  `UPDATE mail_approvals SET mail_list_id = '` + teamAlgolab.String() + `' WHERE id = $1`,
		"the statement": `UPDATE mail_approvals SET commercial_content_absent = NOT COALESCE(commercial_content_absent, false) WHERE id = $1`,
	} {
		t.Run(name, func(t *testing.T) {
			request := w.approved(time.Hour)
			told := len(w.mail.of(w.requested.ID))
			w.exec(change, request.ID)
			w.advance(time.Hour)
			if n := w.fire(); n != 0 {
				t.Errorf("%d went out", n)
			}
			w.nothingSent("changed")
			answer := w.want("changed", request.ID, "pending", "proposed", "submitted,approved,dropped")
			if last := answer.LastEvent; last.Actor != nil || last.Note == nil {
				t.Errorf("recorded as %+v", last)
			}
			if !answer.DeadlineAt.Equal(w.now().Add(7 * 24 * time.Hour)) {
				t.Errorf("deadline %s, want seven days on", answer.DeadlineAt)
			}
			if again := len(w.mail.of(w.requested.ID)); again != told+2 {
				t.Errorf("%d approvers were told, want the 2", again-told)
			}
		})
	}

	// JSON written another way is the same request.
	request := w.approved(time.Hour)
	w.exec(`UPDATE mail_approvals SET body_variables = body_variables || '{}'::jsonb, updated_at = now() WHERE id = $1`, request.ID)
	w.advance(time.Hour)
	if n := w.fire(); n != 1 {
		t.Errorf("an unchanged request: %d went out, want 1", n)
	}
}

// The submitter's change drops the approval; the submitter or an approver
// cancels it. Neither goes out.
func TestAScheduledRequestIsChangedOrCancelled(t *testing.T) {
	w := newApprovalTimeWorld(t)
	request := w.approved(time.Hour)
	changed := w.timed(w.groupRequest("email", "inbox"), 3*time.Hour)
	if status, _, failure := w.act("elif", request.ID, "resubmit", changed); status != 200 {
		t.Fatalf("resubmit = %d %+v", status, failure)
	}
	answer := w.want("resubmitted", request.ID, "pending", "proposed", "submitted,approved,dropped,resubmitted")
	changeOf(t, answer.LastEvent.Changes, "schedule")
	w.advance(time.Hour)
	if n := w.fire(); n != 0 {
		t.Fatal("the version approved before went out")
	}

	w.approve(request.ID, nil)
	w.refused("uye", request.ID, "cancel", nil, 404, "server.not_found")
	w.refused("baska", request.ID, "cancel", nil, 403, "server.forbidden")
	for range 2 {
		if status, _, failure := w.act("elif", request.ID, "cancel", nil); status != 200 {
			t.Fatalf("the submitter cancels = %d %+v", status, failure)
		}
	}
	const history = "submitted,approved,dropped,resubmitted,approved,cancelled"
	w.want("cancelled", request.ID, "approved", "cancelled", history)
	told := len(w.mail.of(w.resolved.ID))
	w.refused("yusuf", request.ID, "approve", nil, 409, "mail_approval.state_conflict")

	other := w.approved(time.Hour)
	if status, _, failure := w.act("yusuf", other.ID, "cancel", nil); status != 200 {
		t.Fatalf("an approver cancels = %d %+v", status, failure)
	}
	notices := w.mail.of(w.resolved.ID)
	if len(notices) != told+2 || notices[len(notices)-1].variables["Decision"] != "cancelled" {
		t.Errorf("the submitter is told %+v", notices[told:])
	}
	w.advance(4 * time.Hour)
	if n := w.fire(); n != 0 {
		t.Errorf("%d cancelled ones went out", n)
	}
	w.nothingSent("cancelled")

	// One that went out is neither cancelled nor resubmitted.
	sent := w.approved(time.Hour)
	w.advance(time.Hour)
	w.fire()
	w.refused("elif", sent.ID, "cancel", nil, 409, "mail_approval.state_conflict")
	w.refused("elif", sent.ID, "resubmit", w.timed(w.mailRequest(), time.Hour), 409, "mail_approval.state_conflict")
}

// Core is asked who leads the Teams when the request goes out: a Team led no
// more is dropped, and none led sends nothing. Core not answering is tried
// again.
func TestTeamLeadershipIsCheckedAgainWhenTheRequestGoesOut(t *testing.T) {
	w := newApprovalTimeWorld(t)
	team := func() uuid.UUID {
		status, request, failure := w.submitAs("lider", w.timed(w.teamSend(teamWeblab, teamAlgolab), time.Hour))
		if status != fiber.StatusCreated {
			t.Fatalf("submit = %d %+v", status, failure)
		}
		return w.approve(request.ID, nil).ID
	}
	partly := team()
	w.advance(time.Hour)
	w.leaders.err = errors.New("core down")
	if n := w.fire(); n != 0 {
		t.Fatal("it went out unasked")
	}
	w.want("core down", partly, "approved", "scheduled/leadership_unavailable", "submitted,approved")
	w.leaders.err = nil
	w.leaders.led[lider.sub] = []teams.Team{weblab}
	w.advance(time.Minute)
	if n := w.fire(); n != 1 {
		t.Fatalf("one Team led: %d went out", n)
	}
	answer := w.want("one Team led", partly, "approved", "fired", "submitted,approved,edited,sent")
	if len(answer.TaskIDs) != 1 || answer.History[2].Actor != nil {
		t.Errorf("sends %v, the drop recorded as %+v", answer.TaskIDs, answer.History[2])
	}
	notices := w.mail.of(w.resolved.ID)
	if len(notices) != 2 || !slices.Equal(notices[1].recipients, []string{lider.email}) || notices[1].variables["Decision"] != "approved" ||
		!strings.Contains(notices[1].variables["DecisionNote"].(string), "gönderimden çıkarıldı") {
		t.Errorf("the submitter is told %+v, want the approval and the Team left out", notices)
	}
	// The first says when it goes; the second, after it went, gives no time,
	// and names who approved it.
	if len(notices) == 2 && (notices[0].variables["ScheduledAt"] == "" || notices[1].variables["ScheduledAt"] != "" ||
		notices[0].variables["DecidedBy"] == "Notify" || notices[1].variables["DecidedBy"] != notices[0].variables["DecidedBy"]) {
		t.Errorf("told %v by %v, then %v by %v", notices[0].variables["ScheduledAt"], notices[0].variables["DecidedBy"],
			notices[1].variables["ScheduledAt"], notices[1].variables["DecidedBy"])
	}

	w.leaders.led[lider.sub] = []teams.Team{weblab, algolab}
	none := team()
	w.leaders.led[lider.sub] = nil
	w.advance(time.Hour)
	if n := w.fire(); n != 0 {
		t.Fatal("none led: it went out")
	}
	w.want("none led", none, "approved", "fire_failed/leadership_lost", "submitted,approved,schedule_failed")
	if got := w.failures(); !slices.Equal(got, []string{"leadership_lost"}) {
		t.Errorf("notices %v", got)
	}
}

// An edit an approver returned and the submitter accepted is that approver's
// approval, not one's of an earlier round.
func TestTheApproverOfTheLastRoundIsNamed(t *testing.T) {
	w := newApprovalTimeWorld(t)
	status, request, failure := w.submitAs("lider", w.timed(w.teamSend(teamWeblab, teamAlgolab), time.Hour))
	if status != fiber.StatusCreated {
		t.Fatalf("submit = %d %+v", status, failure)
	}
	w.approve(request.ID, nil)
	for _, step := range []struct {
		who, action string
		body        any
	}{
		{"lider", "resubmit", w.timed(w.teamSend(teamWeblab, teamAlgolab), 2*time.Hour)},
		{"fatih", "return", map[string]any{"body_variables": map[string]any{"Subject": "Düzenlenmiş konu", "Heading": "x", "BodyHtml": "<p>x</p>"}}},
		{"lider", "accept", nil},
	} {
		if status, _, failure := w.act(step.who, request.ID, step.action, step.body); status != fiber.StatusOK {
			t.Fatalf("%s = %d %+v", step.action, status, failure)
		}
	}
	w.leaders.led[lider.sub] = []teams.Team{weblab}
	w.advance(2 * time.Hour)
	if n := w.fire(); n != 1 {
		t.Fatalf("%d went out", n)
	}
	notices := w.mail.of(w.resolved.ID)
	if last := notices[len(notices)-1].variables; !strings.Contains(last["DecisionNote"].(string), "gönderimden çıkarıldı") || last["DecidedBy"] != fatih.name {
		t.Errorf("told %q by %v, want the Team left out and %s", last["DecisionNote"], last["DecidedBy"], fatih.name)
	}
}

// What cannot be asked is asked again for two hours; what cannot be mended is
// given up at once. Either way nothing goes out and the submitter is told once.
func TestAScheduledRequestThatCannotGoOut(t *testing.T) {
	w := newApprovalTimeWorld(t)
	request := w.approved(time.Hour)
	w.advance(time.Hour)
	w.kc.down = true
	w.fire()
	schedule := w.schedule(request.ID)
	if schedule.State != "scheduled" || schedule.Attempts != 1 || schedule.Error == nil || *schedule.Error != "keycloak_unavailable" ||
		schedule.NextAttemptAt == nil || !schedule.NextAttemptAt.Equal(w.now().Add(time.Minute)) {
		t.Fatalf("after one attempt %+v", schedule)
	}
	w.fire()
	if again := w.schedule(request.ID); again.Attempts != 1 {
		t.Errorf("tried again before its next attempt: %+v", again)
	}
	w.kc.down = false
	w.advance(time.Minute)
	if n := w.fire(); n != 1 {
		t.Fatalf("Keycloak back: %d went out", n)
	}

	down := w.approved(time.Hour)
	w.advance(time.Hour)
	w.kc.down = true
	w.fire()
	w.advance(2 * time.Hour)
	w.fire()
	w.kc.down = false
	w.want("two hours down", down.ID, "approved", "fire_failed/keycloak_unavailable", "submitted,approved,schedule_failed")

	late := w.approved(time.Hour)
	w.advance(4 * time.Hour)
	w.fire()
	w.want("no process ran", late.ID, "approved", "fire_failed/too_late", "submitted,approved,schedule_failed")

	disabled := w.approved(time.Hour)
	w.kc.disabled[elif.sub] = true
	w.advance(time.Hour)
	w.fire()
	w.kc.disabled[elif.sub] = false
	w.want("the submitter is disabled", disabled.ID, "approved", "fire_failed/sender_not_allowed", "submitted,approved,schedule_failed")

	republished := w.approved(time.Hour)
	w.seedTemplate("free.basic", "Serbest Gönderim", "Yeni {{.Subject}}", freeBasicHTML, "{{safeHTML .BodyHtml}}", `[]`)
	w.advance(time.Hour)
	w.fire()
	w.want("the template changed", republished.ID, "approved", "fire_failed/template_republished", "submitted,approved,schedule_failed")

	// Keycloak did not answer for the first notice, and a disabled account
	// gets none.
	if got := w.failures(); !slices.Equal(got, []string{"too_late", "template_republished"}) {
		t.Errorf("notices %v", got)
	}
	if n := w.count(`SELECT count(*) FROM mail_approval_tasks`); n != 1 {
		t.Errorf("%d sends, want the 1 that went out", n)
	}
	// The submitter mends one by submitting it again.
	if status, _, failure := w.act("elif", late.ID, "resubmit", w.timed(w.mailRequest(), time.Hour)); status != 200 {
		t.Errorf("resubmitting one given up = %d %+v", status, failure)
	}
}

// Erasing an account stops the requests that wait and are by the person, to
// them or name them; the others wait on. A restored dump's wait no more.
func TestErasureAndARestoreStopScheduledRequests(t *testing.T) {
	w := newApprovalTimeWorld(t)
	byPerson := w.approved(time.Hour)
	toPerson := w.approve(w.submit("okuyan_yazar", w.timed(with(w.peopleSend(approvalRecipient{Email: "elif@yildizskylab.com", FullName: "Elif Yıldız"},
		approvalRecipient{Email: "ayse@example.com", FullName: "Ayşe Kaya"}), duyuruFields), time.Hour)).ID, nil)
	other := w.approve(w.submit("okuyan_yazar", w.timed(w.mailRequest(), time.Hour)).ID, nil)
	// The approvers' notices name the submitter: an erasure waits for them to
	// be sent.
	w.exec(`DELETE FROM mail_queue`)
	if _, err := w.store.EraseAccount(context.Background(), database.AccountErasure{RequestID: uuid.New(), Subject: elif.sub, Emails: []string{elif.email}}); err != nil {
		t.Fatal(err)
	}
	w.want("by the person", byPerson.ID, "approved", "fire_failed/account_erased", "submitted,approved,schedule_failed")
	w.want("to the person", toPerson.ID, "approved", "fire_failed/account_erased", "submitted,approved,schedule_failed")
	w.want("another's", other.ID, "approved", "scheduled", "submitted,approved")

	before := w.now().Add(time.Second)
	counted, err := w.store.CountRestoredSchedules(context.Background(), before)
	if err != nil || counted.Waiting != 1 {
		t.Fatalf("the dry run counts %+v %v", counted, err)
	}
	if n, err := w.store.CloseRestoredSchedules(context.Background(), before); err != nil || n != 1 {
		t.Fatalf("closed %d %v", n, err)
	}
	w.want("restored", other.ID, "approved", "fire_failed/restored", "submitted,approved,schedule_failed")
	w.advance(time.Hour)
	if n := w.fire(); n != 0 {
		t.Errorf("%d went out", n)
	}
}

// A request too late to be approved that cannot be given up keeps none that
// was approved from going out.
func TestAMissedApprovalThatFailsHoldsNoOneUp(t *testing.T) {
	w := newApprovalTimeWorld(t)
	missed := w.submit("elif", w.timed(w.mailRequest(), time.Hour))
	due := w.approved(time.Hour)
	w.exec(`CREATE FUNCTION refuse_event() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
	w.exec(`CREATE TRIGGER refuse_event BEFORE INSERT ON mail_approval_events FOR EACH ROW WHEN (NEW.kind = 'schedule_failed') EXECUTE FUNCTION refuse_event()`)
	w.advance(time.Hour)
	if n, err := w.first.FireScheduled(context.Background()); n != 1 || err == nil {
		t.Errorf("fired %d, %v; want the approved one, and the error", n, err)
	}
	w.want("approved", due.ID, "approved", "fired", "submitted,approved,sent")
	w.exec(`DROP TRIGGER refuse_event ON mail_approval_events`)
	w.fire()
	w.want("missed", missed.ID, "pending", "fire_failed/approval_missing", "submitted,schedule_failed")
}

// Off (SKYNOTIFY_NEWS_APPROVAL_SCHEDULE) no request takes a time and nothing is
// written; what already waits goes out at its time, or is cancelled.
func TestARequestTakesNoTimeWhileThatIsOff(t *testing.T) {
	w := newApprovalTimeWorld(t)
	waiting, cancelled, now := w.approved(time.Hour), w.approved(time.Hour), w.approved(time.Hour)
	w.handler = w.processWith(false)
	w.app = teamApp(t, w.handler, w.leaders)

	timed := w.timed(w.mailRequest(), 2*time.Hour)
	if status, _, failure := w.submitAs("elif", timed); status != fiber.StatusConflict || failure.Code != "schedule.not_supported" {
		t.Errorf("submit = %d %+v", status, failure)
	}
	request := w.submit("elif", w.mailRequest())
	w.refused("yusuf", request.ID, "approve", map[string]any{"scheduled_at": w.in(2 * time.Hour)}, 409, "schedule.not_supported")
	if status, failure := w.reschedule("yusuf", waiting.ID, map[string]any{"scheduled_at": w.in(2 * time.Hour)}); status != 409 || failure.Code != "schedule.not_supported" {
		t.Errorf("reschedule = %d %+v", status, failure)
	}
	w.refused("elif", waiting.ID, "resubmit", timed, 409, "schedule.not_supported")
	w.want("refused", request.ID, "pending", "", "submitted")
	w.want("still waiting", waiting.ID, "approved", "scheduled", "submitted,approved")
	if answer := w.approve(request.ID, nil); len(answer.TaskIDs) != 1 {
		t.Errorf("a request without a time: sends %v", answer.TaskIDs)
	}

	if status, _, failure := w.act("elif", cancelled.ID, "cancel", nil); status != fiber.StatusOK {
		t.Errorf("cancel = %d %+v", status, failure)
	}
	if status, failure := w.reschedule("yusuf", now.ID, map[string]any{"send_now": true}); status != fiber.StatusOK {
		t.Errorf("send now = %d %+v", status, failure)
	}
	w.first = w.handler
	if n := w.fire(); n != 1 {
		t.Errorf("sent now: %d went out", n)
	}
	w.advance(time.Hour)
	if n := w.fire(); n != 1 {
		t.Errorf("at its time: %d went out", n)
	}
	w.want("at its time", waiting.ID, "approved", "fired", "submitted,approved,sent")
}
