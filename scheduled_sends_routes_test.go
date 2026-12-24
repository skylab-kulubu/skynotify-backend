package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Nerzal/gocloak/v13"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/consent"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/keycloak"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/internal/tracking"
	"github.com/skylab-kulubu/skynotify-backend/internal/unsubscribe"
	"github.com/skylab-kulubu/skynotify-backend/pkg/validator"
)

// Scheduled sends (docs/zamanlanmis-gonderim.md), through the routes production
// registers and the runner every process runs, on a real database. Time passes
// by moving a send's own times back (elapse): every time compared is the
// database's.

// scheduleKeycloak is Keycloak as a firing process asks it: the approval
// tests' people with their roles, who can be disabled, lose a role or be gone,
// and groups that can.
type scheduleKeycloak struct {
	*approverDirectory
	mu       sync.Mutex
	down     bool
	disabled map[string]bool
	gone     map[string]bool
	roles    map[string][]string
	// onUser, when set, runs at each question about a user, before the answer.
	onUser func()
}

var errKeycloakDown = errors.New("keycloak answered 503")

func (k *scheduleKeycloak) set(change func(k *scheduleKeycloak)) {
	k.mu.Lock()
	defer k.mu.Unlock()
	change(k)
}

func (k *scheduleKeycloak) GetUser(ctx context.Context, id string) (*gocloak.User, error) {
	k.mu.Lock()
	hook := k.onUser
	k.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.down {
		return nil, errKeycloakDown
	}
	user, err := k.approverDirectory.GetUser(ctx, id)
	if user == nil || k.gone[id] {
		return nil, err
	}
	user.Enabled, user.EmailVerified = gocloak.BoolP(!k.disabled[id]), gocloak.BoolP(true)
	return user, err
}

func (k *scheduleKeycloak) ClientRolesOf(_ context.Context, clientID, id string) ([]string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.down {
		return nil, errKeycloakDown
	}
	if clientID != "skynotify" {
		return nil, fmt.Errorf("keycloak: no client %q", clientID)
	}
	if roles, ok := k.roles[id]; ok {
		return roles, nil
	}
	for _, person := range approvalPeople {
		if person.sub == id {
			return person.roles, nil
		}
	}
	return nil, nil
}

func (k *scheduleKeycloak) GetGroupMembers(ctx context.Context, id string) ([]*gocloak.User, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.down {
		return nil, errKeycloakDown
	}
	if _, ok := k.groups[id]; !ok {
		return nil, keycloak.ErrGroupNotFound
	}
	return k.approverDirectory.GetGroupMembers(ctx, id)
}

// Where a send is scheduled (main.go); /v1/mail_tasks and /v1/mail_tasks/single
// send at once.
const (
	scheduleListPath   = "/v1/mail_tasks/scheduled/list"
	scheduleSinglePath = "/v1/mail_tasks/scheduled/single"
)

type scheduleWorld struct {
	*approvalWorld
	kc     *scheduleKeycloak
	core   *routeVerdicts
	opts   []mailer.Option
	first  *handlers.ScheduleRunner
	second *handlers.ScheduleRunner
}

func newScheduleWorld(t *testing.T, extra ...mailer.Option) *scheduleWorld {
	t.Helper()
	return newScheduleWorldWith(t, nil, extra...)
}

func newScheduleWorldWith(t *testing.T, handlerOpts []handlers.MailHandlerOption, extra ...mailer.Option) *scheduleWorld {
	t.Helper()
	ring, err := unsubscribe.NewRing(1, map[byte][]byte{1: bytes.Repeat([]byte("k"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	core := &routeVerdicts{reasons: map[string]string{}}
	opts := append([]mailer.Option{purposesOn(), mailer.WithPreferenceGate(mailer.PreferenceGate{
		On: true, Core: core, Links: unsubscribe.Config{On: true, BaseURL: "https://api.example.org/api/skynotify", Ring: ring},
	})}, extra...)
	w := &scheduleWorld{approvalWorld: newApprovalWorldWith(t, 0, handlerOpts, opts...), core: core, opts: opts}
	w.kc = &scheduleKeycloak{approverDirectory: w.directory, disabled: map[string]bool{}, gone: map[string]bool{}, roles: map[string][]string{}}
	w.seedTemplate("mail.schedule-failed", "Zamanlanmış gönderim yapılamadı", "Zamanladığın gönderim yapılamadı",
		`<p>{{.TemplateName}} | {{.AudienceName}} | {{.ScheduledAt}} | {{.Reason}} | {{.ReasonText}} | {{.SendUrl}}</p>`, "{{.ReasonText}}", `[]`)
	w.first, w.second = w.process(), w.process()
	return w
}

// process is another SkyNotify process on the same database.
func (w *scheduleWorld) process() *handlers.ScheduleRunner {
	return handlers.NewScheduleRunner(w.store, mailer.NewMailer(w.store, mailer.SMTPConfig{}, mailer.SenderOn, w.opts...),
		w.kc, nil, "skynotify", "https://notify.example.org/")
}

func (w *scheduleWorld) fire(runner *handlers.ScheduleRunner) int {
	w.t.Helper()
	fired, err := runner.FireDue(context.Background())
	if err != nil {
		w.t.Fatal(err)
	}
	return fired
}

// at is the time d from now, as the panel writes it: with Istanbul's offset.
func at(d time.Duration) string {
	return time.Now().Add(d).In(time.FixedZone("Europe/Istanbul", 3*60*60)).Format(time.RFC3339)
}

type scheduledSend struct {
	ID          uuid.UUID       `json:"id"`
	Status      string          `json:"status"`
	ScheduledAt *time.Time      `json:"scheduled_at"`
	CancelledAt *time.Time      `json:"cancelled_at"`
	Variables   json.RawMessage `json:"body_variables"`
	Audience    struct {
		RecipientEmail *string `json:"recipient_email"`
	} `json:"audience"`
	Schedule *struct {
		ScheduledAt   time.Time  `json:"scheduled_at"`
		State         string     `json:"state"`
		FiredAt       *time.Time `json:"fired_at"`
		Attempts      int        `json:"attempts"`
		Error         *string    `json:"error"`
		NextAttemptAt *time.Time `json:"next_attempt_at"`
		Revision      int        `json:"revision"`
	} `json:"schedule"`
}

// error is the schedule's error, "" for none.
func (s scheduledSend) error() string {
	if s.Schedule == nil || s.Schedule.Error == nil {
		return ""
	}
	return *s.Schedule.Error
}

// scheduleList schedules a list send, as yusuf, 11 minutes ahead.
func (w *scheduleWorld) scheduleList(extra map[string]any) uuid.UUID {
	w.t.Helper()
	return w.schedule(scheduleListPath, with(with(w.listSend(), duyuruFields), extra))
}

func (w *scheduleWorld) scheduleSingle(email string) uuid.UUID {
	w.t.Helper()
	return w.schedule(scheduleSinglePath, with(w.singleSendTo(email, "Alıcı", false), duyuruFields))
}

func (w *scheduleWorld) schedule(path string, send map[string]any) uuid.UUID {
	w.t.Helper()
	if _, set := send["scheduled_at"]; !set {
		send["scheduled_at"] = at(11 * time.Minute)
	}
	var created scheduledSend
	status, raw := w.call("yusuf", http.MethodPost, path, send, &created)
	if status != fiber.StatusCreated || created.Status != "scheduled" || created.ScheduledAt == nil {
		w.t.Fatalf("POST %s = %d %s, want 201 scheduled", path, status, raw)
	}
	if want, _ := time.Parse(time.RFC3339, send["scheduled_at"].(string)); !created.ScheduledAt.Equal(want) {
		w.t.Fatalf("scheduled at %s, want %s", created.ScheduledAt, want)
	}
	return created.ID
}

func (w *scheduleWorld) read(task uuid.UUID) scheduledSend {
	w.t.Helper()
	var send scheduledSend
	if status, raw := w.call("baska", http.MethodGet, "/v1/mail_tasks/"+task.String(), nil, &send); status != fiber.StatusOK || send.Schedule == nil {
		w.t.Fatalf("GET the send = %d %s, want 200 with its schedule", status, raw)
	}
	return send
}

func (w *scheduleWorld) exec(query string, args ...any) {
	w.t.Helper()
	if _, err := w.store.Conn.Exec(context.Background(), query, args...); err != nil {
		w.t.Fatal(err)
	}
}

// elapse lets d pass for a send.
func (w *scheduleWorld) elapse(task uuid.UUID, d time.Duration) {
	w.t.Helper()
	w.exec(`UPDATE mail_tasks SET scheduled_at = scheduled_at - make_interval(secs => $2),
	            schedule_due_at = schedule_due_at - make_interval(secs => $2) WHERE id = $1`, task, d.Seconds())
}

func (w *scheduleWorld) refused(who, method, path string, body any, want int, code string) map[string]any {
	w.t.Helper()
	var failure struct {
		Code   string         `json:"code"`
		Params map[string]any `json:"params"`
	}
	status, raw := w.call(who, method, path, body, nil)
	_ = json.Unmarshal(raw, &failure)
	if status != want || failure.Code != code {
		w.t.Errorf("%s %s as %s = %d %s, want %d %s", method, path, who, status, raw, want, code)
	}
	return failure.Params
}

// noticesTo is the reason texts of the failure notices queued to address.
func (w *scheduleWorld) noticesTo(address string) []string {
	w.t.Helper()
	rows, err := w.store.Conn.Query(context.Background(), `
		SELECT q.body_html FROM mail_queue q JOIN mail_tasks t ON t.id = q.task_id JOIN templates p ON p.id = t.template_id
		WHERE p.key = 'mail.schedule-failed' AND q.recipient_email = $1 AND q.priority = 1 ORDER BY q.created_at`, address)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, body)
	}
	return out
}

func (w *scheduleWorld) kinds(task uuid.UUID) []string {
	w.t.Helper()
	var events []handlers.MailTaskEvent
	if status, raw := w.call("baska", http.MethodGet, "/v1/mail_tasks/"+task.String()+"/events", nil, &events); status != fiber.StatusOK {
		w.t.Fatalf("GET the events = %d %s", status, raw)
	}
	kinds := make([]string, len(events))
	for i, event := range events {
		kinds[i] = event.Kind
	}
	return kinds
}

// A list send set for later writes nobody's mail until its time. Then it goes
// out once, though two processes fire at the same moment again and again: to
// who is on the list by then and wants it, with the template version it was
// scheduled with.
func TestAScheduledListSendGoesOutOnceToWhoIsOnTheListThen(t *testing.T) {
	w := newScheduleWorld(t)
	ctx := context.Background()
	task := w.scheduleList(nil)

	if rows := w.queuedRows(task); len(rows) != 0 {
		t.Fatalf("%d rows were written when the send was scheduled", len(rows))
	}
	if fired := w.fire(w.first); fired != 0 {
		t.Fatalf("%d sends fired before their time", fired)
	}
	if send := w.read(task); send.Status != "scheduled" || send.Schedule.State != "scheduled" || send.Schedule.FiredAt != nil {
		t.Fatalf("before its time the send reads %+v", send)
	}
	var listed []scheduledSend
	if status, raw := w.call("baska", http.MethodGet, "/v1/mail_tasks?status=scheduled", nil, &listed); status != fiber.StatusOK || len(listed) != 1 || listed[0].ID != task {
		t.Fatalf("the scheduled sends: %d %s", status, raw)
	}
	var summary handlers.SendSummary
	if status, raw := w.call("baska", http.MethodGet, "/v1/mail_tasks/summary", nil, &summary); status != fiber.StatusOK {
		t.Fatalf("summary: %d %s", status, raw)
	}
	if s := summary.Engine.Schedules; summary.SendCounts.Scheduled != 1 || summary.SendCounts.Sending != 0 || s.Waiting != 1 || s.Next7Days != 1 || s.NextAt == nil {
		t.Fatalf("the summary counts %+v and %+v, want one send scheduled", summary.SendCounts, s)
	}

	// Between the two: Zeynep joins the list, Mehmet turns the category off,
	// Veli's address leaves through SkyNotify's link, and the template is
	// published anew.
	for _, r := range []struct{ name, email string }{{"Zeynep Ak", "zeynep@example.com"}, {"Veli Can", "veli@example.com"}} {
		if _, err := w.store.AddRecipientToMailingList(ctx, database.AddRecipientToMailingListParams{MailListID: w.list.ID, FullName: r.name, Email: r.email}); err != nil {
			t.Fatal(err)
		}
	}
	w.exec(`INSERT INTO mail_unsubscribes (address, stream, source) VALUES ('veli@example.com', 'duyuru', 'link')`)
	w.core.set(func(f *routeVerdicts) { f.reasons["mehmet@example.com"] = consent.ReasonOptedOut })
	w.seedTemplate("free.basic", "Serbest Gönderim", "{{.Subject}}", `<h1>YENİ SÜRÜM {{.Heading}}</h1>{{safeHTML .BodyHtml}}`, "yeni", `[]`)

	w.elapse(task, 11*time.Minute)
	var wg sync.WaitGroup
	var mu sync.Mutex
	fired := 0
	for i := range 8 {
		wg.Go(func() {
			n, err := []*handlers.ScheduleRunner{w.first, w.second}[i%2].FireDue(ctx)
			mu.Lock()
			defer mu.Unlock()
			fired += n
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if fired != 1 {
		t.Errorf("the send fired %d times", fired)
	}
	if fired := w.fire(w.second); fired != 0 {
		t.Errorf("a send that has gone out fired again")
	}

	if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1`, task); n != 4 {
		t.Fatalf("%d rows, want one for each of the 4 on the list now", n)
	}
	for _, want := range []struct{ email, status, failure string }{
		{"ayse@example.com", "pending", ""}, {"zeynep@example.com", "pending", ""},
		{"mehmet@example.com", "failed", "preference: opted_out"}, {"veli@example.com", "failed", "suppressed: unsubscribed"},
	} {
		if status, failure, _ := w.queueRow(task, want.email); status != want.status || failure != want.failure {
			t.Errorf("%s: %s %q, want %s %q", want.email, status, failure, want.status, want.failure)
		}
	}
	if body := w.queuedRows(task)["ayse@example.com"].BodyHtml; body == nil || strings.Contains(*body, "YENİ SÜRÜM") || !strings.Contains(*body, "Ayşe Kaya") {
		t.Errorf("the mail is of another version than the one scheduled: %v", body)
	}
	send := w.read(task)
	if send.Status != "sending" || send.Schedule.State != "fired" || send.Schedule.FiredAt == nil || send.Schedule.Attempts != 1 || send.error() != "" {
		t.Errorf("after its time the send reads %+v %+v", send, send.Schedule)
	}
	if kinds := w.kinds(task); !slices.Equal(kinds, []string{"created", "scheduled", "fired", "queued"}) {
		t.Errorf("events %v", kinds)
	}
	if n := w.count(`SELECT count(*) FROM mail_engine_events WHERE kind = 'schedule_fired'`); n != 1 {
		t.Errorf("%d schedule_fired events, want 1", n)
	}
}

// Two processes share what is due: each send goes out once, by one of them,
// while its sender cancels some of them at the same moment. A cancelled send
// wrote no row, and one that went out was not cancelled as a schedule.
func TestTwoProcessesAndACancelNeverDoubleASend(t *testing.T) {
	w := newScheduleWorld(t)
	ctx := context.Background()
	const sends = 24
	tasks := make([]uuid.UUID, sends)
	for i := range tasks {
		tasks[i] = w.scheduleSingle(fmt.Sprintf("uye%d@example.com", i))
		w.elapse(tasks[i], 11*time.Minute)
	}
	var wg sync.WaitGroup
	for _, runner := range []*handlers.ScheduleRunner{w.first, w.second, w.process()} {
		wg.Go(func() {
			if _, err := runner.FireDue(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Go(func() {
		for i := sends - 1; i >= 0; i -= 2 {
			w.call("yusuf", http.MethodPost, "/v1/mail_tasks/"+tasks[i].String()+"/cancel", nil, nil)
		}
	})
	wg.Wait()
	w.fire(w.first)

	fired, cancelled := 0, 0
	for i, task := range tasks {
		rows := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1`, task)
		switch send := w.read(task); send.Schedule.State {
		case "fired":
			fired++
			if rows != 1 || send.Schedule.Attempts != 1 {
				t.Errorf("send %d fired with %d rows in %d attempts, want 1 and 1", i, rows, send.Schedule.Attempts)
			}
		case "cancelled":
			cancelled++
			if rows != 0 || i%2 == 0 {
				t.Errorf("send %d is cancelled with %d rows", i, rows)
			}
		default:
			t.Errorf("send %d is %s", i, send.Schedule.State)
		}
	}
	if fired+cancelled != sends || fired < sends/2 {
		t.Errorf("%d fired, %d cancelled of %d", fired, cancelled, sends)
	}
}

// While Keycloak or core does not answer nothing is sent and the send is tried
// again, later and later; it goes out once they do. Two hours after its time
// it is given up: no row, and its sender is told.
func TestAScheduledSendWaitsForKeycloakAndCoreForTwoHours(t *testing.T) {
	w := newScheduleWorld(t)
	late, never := w.scheduleList(nil), w.scheduleSingle("ayse@example.com")
	w.elapse(late, 11*time.Minute)

	w.kc.set(func(k *scheduleKeycloak) { k.down = true })
	w.fire(w.first)
	if fired := w.fire(w.second); fired != 0 {
		t.Fatal("the send was tried again at once")
	}
	waits := func(task uuid.UUID, reason string, attempts int, wait time.Duration) {
		t.Helper()
		send := w.read(task)
		if send.Status != "scheduled" || send.error() != reason || send.Schedule.Attempts != attempts || send.Schedule.NextAttemptAt == nil {
			t.Fatalf("the send reads %+v %+v (%s), want it waiting after attempt %d: %s", send, send.Schedule, send.error(), attempts, reason)
		}
		if left := time.Until(*send.Schedule.NextAttemptAt); left < wait-20*time.Second || left > wait+20*time.Second {
			t.Errorf("attempt %d is tried again in %s, want %s", attempts, left, wait)
		}
	}
	waits(late, "keycloak_unavailable", 1, time.Minute)

	w.kc.set(func(k *scheduleKeycloak) { k.down = false })
	w.core.set(func(f *routeVerdicts) { f.down = true })
	w.elapse(late, time.Minute)
	w.fire(w.second)
	waits(late, "preference_unavailable", 2, 2*time.Minute)
	if rows := w.queuedRows(late); len(rows) != 0 {
		t.Fatalf("%d rows were written while core was down", len(rows))
	}
	w.core.set(func(f *routeVerdicts) { f.down = false })
	w.elapse(late, 2*time.Minute)
	if fired := w.fire(w.first); fired != 1 || len(w.queuedRows(late)) != 2 {
		t.Fatalf("%d sends fired with %d rows once core answered, want 1 and 2", fired, len(w.queuedRows(late)))
	}

	// The other one never gets an answer: an attempt every 10 minutes at the
	// end, the last one two hours after its time.
	w.core.set(func(f *routeVerdicts) { f.down = true })
	w.elapse(never, 11*time.Minute)
	for attempt, wait := range []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 10 * time.Minute} {
		w.fire(w.first)
		waits(never, "preference_unavailable", attempt+1, wait)
		w.elapse(never, wait)
	}
	w.exec(`UPDATE mail_tasks SET scheduled_at = now() - interval '117 minutes', schedule_due_at = now() WHERE id = $1`, never)
	w.fire(w.first)
	waits(never, "preference_unavailable", 6, 3*time.Minute)
	w.elapse(never, 3*time.Minute)
	w.fire(w.first)
	if send := w.read(never); send.Status != "fire_failed" || send.Schedule.State != "fire_failed" || send.error() != "preference_unavailable" || send.Schedule.NextAttemptAt != nil {
		t.Fatalf("two hours on the send reads %+v (%s), want it given up", send, send.error())
	}
	w.core.set(func(f *routeVerdicts) { f.down = false })
	w.elapse(never, time.Hour)
	if fired := w.fire(w.second); fired != 0 || len(w.queuedRows(never)) != 0 {
		t.Fatal("a send given up went out after all")
	}
	if kinds := w.kinds(never); !slices.Equal(kinds, []string{"created", "scheduled", "schedule_failed"}) {
		t.Errorf("events %v", kinds)
	}
	notices := w.noticesTo(yusuf.email)
	if len(notices) != 1 || !strings.Contains(notices[0], "Serbest Gönderim | Alıcı | ") || !strings.Contains(notices[0], "tercihleri iki saat boyunca okunamadı") ||
		!strings.Contains(notices[0], "https://notify.example.org/mail-tasks/show/"+never.String()) {
		t.Errorf("the sender was told %q", notices)
	}
	var summary handlers.SendSummary
	w.call("baska", http.MethodGet, "/v1/mail_tasks/summary", nil, &summary)
	if e := summary.Engine.Last24Hours; summary.SendCounts.FireFailed != 1 || e.ScheduleFailures != 1 || e.SchedulesFired != 1 {
		t.Errorf("the summary counts %+v and %+v", summary.SendCounts, e)
	}
}

// What can change between scheduling a send and its time is checked again at
// its time: such a send does not go out, says why, and is not tried again.
func TestAScheduledSendIsCheckedAgainAtItsTime(t *testing.T) {
	w := newScheduleWorld(t)
	ctx := context.Background()
	reset := func() {
		w.kc.set(func(k *scheduleKeycloak) {
			clear(k.disabled)
			clear(k.gone)
			clear(k.roles)
		})
		w.core.set(func(f *routeVerdicts) { f.unknown = false })
	}
	list := func(name string, people int) uuid.UUID {
		created, err := w.store.CreateMailingList(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		for i := range people {
			if _, err := w.store.AddRecipientToMailingList(ctx, database.AddRecipientToMailingListParams{
				MailListID: created.ID, FullName: "Üye", Email: fmt.Sprintf("uye%d@example.com", i)}); err != nil {
				t.Fatal(err)
			}
		}
		return created.ID
	}
	archived, empty, group := list("Arşivlenen", 1), list("Boş", 0), uuid.New()
	w.kc.groups[group.String()] = []*gocloak.User{elif.user()}
	other := w.seedTemplate("club.other", "Eski Duyuru", "Eski", "<p>{{.Heading}}</p>", "eski", `[]`)
	holds := func(roles ...string) func() {
		return func() { w.kc.set(func(k *scheduleKeycloak) { k.roles[yusuf.sub] = roles }) }
	}

	for _, tc := range []struct {
		name   string
		single bool
		extra  map[string]any
		change func()
		want   string
		told   bool
	}{
		{"the sender's account is disabled", false, nil, func() { w.kc.set(func(k *scheduleKeycloak) { k.disabled[yusuf.sub] = true }) }, "sender_not_allowed", false},
		{"the sender's account is gone", false, nil, func() { w.kc.set(func(k *scheduleKeycloak) { k.gone[yusuf.sub] = true }) }, "sender_not_allowed", false},
		{"the sender may send only to people now", false, nil, holds("skynotify:mails:send"), "sender_not_allowed", true},
		{"the sender may send to nobody now", true, nil, holds("skynotify:access"), "sender_not_allowed", true},
		{"the list is archived", false, map[string]any{"mail_list_id": archived}, func() { w.exec(`UPDATE mailing_lists SET archived_at = now() WHERE id = $1`, archived) }, "audience_unavailable", true},
		{"nobody is on the list", false, map[string]any{"mail_list_id": empty}, func() {}, "audience_empty", true},
		{"the group is gone", false, map[string]any{"mail_list_id": group}, func() { w.kc.set(func(k *scheduleKeycloak) { delete(k.groups, group.String()) }) }, "audience_unavailable", true},
		{"the template is archived", false, map[string]any{"template_id": other.ID}, func() { w.exec(`UPDATE templates SET archived_at = now() WHERE id = $1`, other.ID) }, "template_unavailable", true},
		{"the category's team is no team", false, nil, func() { w.core.set(func(f *routeVerdicts) { f.unknown = true }) }, "category_unknown", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer reset()
			before := len(w.noticesTo(yusuf.email))
			var task uuid.UUID
			if tc.single {
				task = w.scheduleSingle("ayse@example.com")
			} else {
				task = w.scheduleList(tc.extra)
			}
			tc.change()
			w.elapse(task, 11*time.Minute)
			if fired := w.fire(w.first); fired != 0 {
				t.Fatal("the send went out")
			}
			send := w.read(task)
			if send.Status != "fire_failed" || send.error() != tc.want || len(w.queuedRows(task)) != 0 {
				t.Errorf("the send reads %s (%s) with %d rows, want fire_failed (%s) and none", send.Status, send.error(), len(w.queuedRows(task)), tc.want)
			}
			if told := len(w.noticesTo(yusuf.email)) > before; told != tc.told {
				t.Errorf("the sender was told: %v, want %v", told, tc.told)
			}
		})
	}

	// A group's members of its time, by their accounts.
	task := w.scheduleList(map[string]any{"mail_list_id": w.group})
	w.directory.groups[w.group.String()] = []*gocloak.User{fatih.user()}
	w.elapse(task, 11*time.Minute)
	if fired := w.fire(w.first); fired != 1 {
		t.Fatalf("%d sends fired, want the group's", fired)
	}
	if rows := w.queuedRows(task); len(rows) != 1 || rows[fatih.email].Subject == "" {
		t.Errorf("the group's send went to %d people, want its member of then", len(rows))
	}
}

// A send that no process could try in time does not go out hours late.
func TestAScheduledSendFoundTooLateDoesNotGoOut(t *testing.T) {
	w := newScheduleWorld(t)
	task := w.scheduleList(nil)
	w.elapse(task, 11*time.Minute+3*time.Hour)
	if fired := w.fire(w.first); fired != 0 {
		t.Fatal("a send went out 3 hours late")
	}
	if send := w.read(task); send.Status != "fire_failed" || send.error() != "too_late" {
		t.Errorf("the send reads %s (%s)", send.Status, send.error())
	}
	if notices := w.noticesTo(yusuf.email); len(notices) != 1 || !strings.Contains(notices[0], "zamanında başlatılamadı") {
		t.Errorf("the sender was told %q", notices)
	}
}

// A process that shuts down while it fires gives the send back at once, with
// nothing written and no attempt counted: the next one does not wait for the
// lease.
func TestAShutdownGivesTheSendBack(t *testing.T) {
	w := newScheduleWorld(t)
	task := w.scheduleList(nil)
	w.elapse(task, 11*time.Minute)

	workers, stop := context.WithCancel(context.Background())
	defer stop()
	w.kc.set(func(k *scheduleKeycloak) { k.onUser = stop })
	if fired, err := w.first.FireDue(workers); err != nil || fired != 0 {
		t.Fatalf("a stopped process fired %d sends: %v", fired, err)
	}
	w.kc.set(func(k *scheduleKeycloak) { k.onUser = nil })
	if send := w.read(task); send.Schedule.State != "scheduled" || send.Schedule.Attempts != 0 || send.error() != "" {
		t.Fatalf("after the shutdown the send reads %+v (%s)", send.Schedule, send.error())
	}
	if fired := w.fire(w.second); fired != 1 || len(w.queuedRows(task)) != 2 {
		t.Fatalf("the other process fired %d sends", fired)
	}
}

// A mail to one person set for later is, at its time, the mail it would have
// been at once: islem keeps its statement, asks for no preference and goes in
// the system lane; a tracked one goes in the bulk lane, tracked for the account
// its address has by then.
func TestAScheduledSingleMailGoesOutAsTheMailItIs(t *testing.T) {
	prefs, accounts := &routePreferences{}, &laterAccounts{}
	w := newScheduleWorld(t, mailer.WithTracking(mailer.Tracking{
		Config:      tracking.Config{Mode: tracking.ModeOn, BaseURL: "https://api.example.test/api/skynotify", CoreURL: "http://core.invalid"},
		Preferences: prefs, Accounts: accounts,
	}))
	prefs.store, accounts.directory, w.directory.store = w.store, w.directory, w.store
	notSensitive := false
	w.setFreeBasic(false, &notSensitive)
	w.core.set(func(f *routeVerdicts) { f.reasons["ayse@example.com"] = consent.ReasonOptedOut })
	w.exec(`INSERT INTO mail_unsubscribes (address, stream, source) VALUES ('ayse@example.com', 'duyuru', 'link')`)

	for _, tc := range []struct {
		name    string
		send    map[string]any
		lane    mailer.Priority
		tracked bool
	}{
		{"islem", with(w.singleSendTo("ayse@example.com", "Ayşe Kaya", false), islemFields), mailer.PrioritySystem, false},
		{"islem, tracked", with(w.singleSendTo(elif.email, "Elif", true), islemFields), mailer.PriorityBulk, true},
		{"duyuru, tracked", with(w.singleSendTo(elif.email, "Elif", true), duyuruFields), mailer.PriorityBulk, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Nobody's account is looked for before the mail's time.
			delete(w.directory.users, strings.ToLower(elif.email))
			asks := w.directory.accountAsks
			later := w.schedule(scheduleSinglePath, with(tc.send, nil))
			if w.directory.accountAsks != asks {
				t.Error("scheduling the mail asked for its recipient's account")
			}
			w.account(elif, true, true)
			now := w.sendSingle(tc.send).ID
			w.elapse(later, 11*time.Minute)
			if fired := w.fire(w.first); fired != 1 {
				t.Fatalf("%d mails fired: %+v", fired, w.read(later))
			}

			type mail struct {
				purpose, category, status, unsubscribe, sub, reason string
				statement, requested, token                         bool
				lane                                                mailer.Priority
				links                                               int
			}
			read := func(task uuid.UUID) mail {
				p, email := w.purposeOf(task), tc.send["recipient_email"].(string)
				requested, row := w.onlyRow(task)
				status, failure, _ := w.queueRow(task, email)
				return mail{str(p.purpose), str(p.category), status + failure, fmt.Sprint(w.count(`SELECT count(list_unsubscribe_url) FROM mail_queue WHERE task_id = $1`, task)),
					row.sub, row.reason, p.transactional != nil && *p.transactional, requested, len(row.token) == tracking.RecipientTokenBytes, w.laneOf(task),
					w.count(`SELECT count(*) FROM mail_task_links WHERE task_id = $1`, task)}
			}
			got, want := read(later), read(now)
			if got != want {
				t.Errorf("the scheduled mail is %+v, the one sent at once %+v", got, want)
			}
			if got.purpose != tc.send["purpose"] || got.statement != (tc.send["purpose"] == "islem") || got.lane != tc.lane || got.status != "pending" {
				t.Errorf("the mail is %+v, want it pending in lane %d", got, tc.lane)
			}
			if got.requested != tc.tracked || got.token != tc.tracked || (tc.tracked && got.sub != elif.sub) {
				t.Errorf("the mail is %+v, tracked %v wanted", got, tc.tracked)
			}
		})
	}
	for _, open := range append(append([]int{}, w.directory.openTx...), prefs.openTx...) {
		if open != 0 {
			t.Errorf("asked with a transaction open: Keycloak %v, core %v", w.directory.openTx, prefs.openTx)
			break
		}
	}
}

// waitForLock waits until a statement of like waits for a lock.
func (w *scheduleWorld) waitForLock(like string) {
	w.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); w.count(`SELECT count(*) FROM pg_stat_activity
	    WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE $1`, like) == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			w.t.Fatalf("nothing waits for a lock in %s", like)
		}
	}
}

// An account erased while a mail to it goes out is left no mail: a send taken
// but not written yet is stopped under the process firing it, and one whose
// rows are being written is waited for, then its row deleted.
func TestAnErasureWhileASendGoesOutLeavesNoMail(t *testing.T) {
	w := newScheduleWorld(t)
	ctx := context.Background()
	erase := func() (map[string]int64, error) {
		receipt, err := w.store.EraseAccount(ctx, database.AccountErasure{RequestID: uuid.New(), Subject: uuid.NewString(), Emails: []string{"ayse@example.com"}})
		if err != nil {
			return nil, err
		}
		return receipt.StepCounts()
	}
	failures := func() int {
		return w.count(`SELECT count(*) FROM mail_engine_events WHERE kind = 'schedule_fire_failed'`)
	}

	taken := w.scheduleSingle("ayse@example.com")
	w.elapse(taken, 11*time.Minute)
	w.kc.set(func(k *scheduleKeycloak) {
		k.onUser = func() {
			if counts, err := erase(); err != nil || counts[database.AccountErasureSchedulesStopped] != 1 {
				t.Errorf("the erasure under the firing process: %v, %v", counts, err)
			}
		}
	})
	if fired := w.fire(w.first); fired != 0 {
		t.Errorf("the send went out after the erasure stopped it")
	}
	w.kc.set(func(k *scheduleKeycloak) { k.onUser = nil })
	if send := w.read(taken); send.Status != "fire_failed" || send.error() != "account_erased" || len(w.queuedRows(taken)) != 0 {
		t.Errorf("the stopped send reads %s (%s) with %d rows", send.Status, send.error(), len(w.queuedRows(taken)))
	}
	if notices := w.noticesTo(yusuf.email); failures() != 1 || len(notices) != 0 {
		t.Errorf("the engine counts %d failures and the sender was told %q, want 1 and nothing", failures(), notices)
	}

	// Its rows are written and not committed: the transaction's last write is
	// held up.
	written := w.scheduleSingle("ayse@example.com")
	w.elapse(written, 11*time.Minute)
	gate, err := w.store.Conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Rollback(ctx) }()
	if _, err := gate.Exec(ctx, `LOCK TABLE mail_engine_events IN EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		if fired, err := w.first.FireDue(ctx); err != nil || fired != 1 {
			t.Errorf("%d sends fired beside the erasure: %v", fired, err)
		}
	})
	w.waitForLock("%RecordMailEngineEvent%")
	wg.Go(func() {
		counts, err := erase()
		if err != nil || counts[database.AccountErasureSchedulesStopped] != 0 || counts[database.AccountErasureQueueRowsDeleted] != 1 {
			t.Errorf("the erasure beside the firing process: %v, %v; want its 1 row deleted", counts, err)
		}
	})
	w.waitForLock("%account_erased%")
	if err := gate.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if send := w.read(written); send.Schedule.State != "fired" || w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1`, written) != 0 || failures() != 1 {
		t.Errorf("the send that went out reads %+v; want it fired, with no row left", send.Schedule)
	}
}

func TestSchedulingRefusals(t *testing.T) {
	w := newScheduleWorld(t)
	list := with(w.listSend(), duyuruFields)
	single := with(w.singleSendTo("ayse@example.com", "Ayşe", false), duyuruFields)
	later := map[string]any{"scheduled_at": at(time.Hour)}

	params := w.refused("yusuf", http.MethodPost, scheduleListPath, with(list, map[string]any{"scheduled_at": at(9 * time.Minute)}), 400, "schedule.too_soon")
	if earliest, err := time.Parse(time.RFC3339, fmt.Sprint(params["earliest"])); err != nil || time.Until(earliest) > 10*time.Minute {
		t.Errorf("too_soon params %v (%v)", params, err)
	}
	w.refused("yusuf", http.MethodPost, scheduleSinglePath, with(single, map[string]any{"scheduled_at": at(-time.Hour)}), 400, "schedule.too_soon")
	params = w.refused("yusuf", http.MethodPost, scheduleListPath, with(list, map[string]any{"scheduled_at": at(30*24*time.Hour + time.Minute)}), 400, "schedule.too_far")
	if _, err := time.Parse(time.RFC3339, fmt.Sprint(params["latest"])); err != nil {
		t.Errorf("too_far params %v (%v)", params, err)
	}
	w.refused("yusuf", http.MethodPost, scheduleListPath, with(list, with(later, map[string]any{"mail_list_id": uuid.New()})), 422, "mail.audience_unavailable")
	w.refused("yusuf", http.MethodPost, scheduleListPath, list, 400, "validation.error")
	w.refused("yusuf", http.MethodPost, scheduleSinglePath, with(single, map[string]any{"scheduled_at": nil}), 400, "validation.error")
	w.refused("yusuf", http.MethodPost, scheduleListPath, with(list, with(later, map[string]any{"attachments": []any{pdfAttachment("a.pdf", ticketPDF)}})), 400, "attachment.not_allowed")
	w.refused("yusuf", http.MethodPost, scheduleSinglePath, with(single, with(later, map[string]any{"attachments": []any{pdfAttachment("a.pdf", ticketPDF)}})), 400, "attachment.service_only")
	w.refused("yusuf", http.MethodPost, scheduleSinglePath, with(single, with(later, map[string]any{"erase_after_send": true})), 400, "mail_task.erase_after_send_not_allowed")
	broken := w.seedTemplate("club.broken", "Bozuk", "{{.Heading.Yok}}", "<p>x</p>", "x", `[]`)
	if params := w.refused("yusuf", http.MethodPost, scheduleSinglePath, with(single, with(later, map[string]any{"template_id": broken.ID})), 422, "schedule.content_invalid"); params["error"] == nil {
		t.Errorf("content_invalid params %v", params)
	}
	// So is a list's mail that would fail for everyone on it.
	w.refused("yusuf", http.MethodPost, scheduleListPath, with(list, with(later, map[string]any{"template_id": broken.ID})), 422, "schedule.content_invalid")
	// A variable the template uses is there, empty or not, a Required one not
	// empty: nobody would see the mail go out without it.
	letter := w.seedTemplate("club.letter", "Mektup", "{{.Konu}}", "<p>{{.Metin}}</p>{{if .Not}}<p>{{.Not}}</p>{{end}}", "x", `[{"name": "Konu", "reason": "Konusuz posta gitmez."}]`)
	for _, tc := range []struct {
		variables map[string]any
		missing   []any
	}{
		{map[string]any{}, []any{"Konu", "Metin", "Not"}},
		{map[string]any{"Konu": "Duyuru", "Metin": nil, "Not": ""}, []any{"Metin"}},
		{map[string]any{"Konu": "", "Metin": "", "Not": ""}, []any{"Konu"}},
	} {
		send := with(later, map[string]any{"template_id": letter.ID, "body_variables": tc.variables})
		for path, body := range map[string]map[string]any{scheduleListPath: with(list, send), scheduleSinglePath: with(single, send)} {
			if params := w.refused("yusuf", http.MethodPost, path, body, 400, "schedule.variables_missing"); !reflect.DeepEqual(params["missing"], tc.missing) {
				t.Errorf("%s with %v misses %v, want %v", path, tc.variables, params["missing"], tc.missing)
			}
		}
	}

	// The routes that send at once refuse a time, whatever else the body says,
	// and name the one that takes it. An image from before scheduling, which
	// would not know the field, has neither of those: under /scheduled/ it
	// answers what any path without a route does.
	for path, scheduling := range map[string]string{"/v1/mail_tasks": scheduleListPath, "/v1/mail_tasks/single": scheduleSinglePath} {
		send := map[string]map[string]any{scheduleListPath: list, scheduleSinglePath: single}[scheduling]
		for _, when := range []string{at(time.Hour), at(-time.Hour)} {
			if params := w.refused("yusuf", http.MethodPost, path, with(send, map[string]any{"scheduled_at": when}), 422, "schedule.wrong_endpoint"); params["endpoint"] != scheduling {
				t.Errorf("%s names %v, want %s", path, params["endpoint"], scheduling)
			}
		}
		w.refused("yusuf", http.MethodPost, path, with(send, with(later, map[string]any{"template_id": broken.ID, "purpose": "yok"})), 422, "schedule.wrong_endpoint")
	}
	if status, raw := w.call("yusuf", http.MethodPost, "/v1/mail_tasks/scheduled/before", with(list, later), nil); status != fiber.StatusNotFound {
		t.Errorf("a path without a route = %d %s, want 404", status, raw)
	}

	// Whoever must ask for approval cannot get around it with a time, and
	// what cannot be scheduled is refused, never sent at once.
	w.refused("elif", http.MethodPost, scheduleListPath, with(list, later), 403, "server.forbidden")
	w.refused("elif", http.MethodPost, "/v1/mail_approvals", with(list, later), 409, "schedule.not_supported")
	w.refused("elif", http.MethodPost, "/v1/mail_approvals", with(with(w.peopleSend(ayseKaya), duyuruFields), later), 409, "schedule.not_supported")
	w.refused("yusuf", http.MethodPost, "/v1/mail_tasks/form-source", with(map[string]any{
		"form_source_id": uuid.New(), "template_id": w.freeBasic.ID, "body_variables": map[string]any{}}, later), 409, "schedule.not_supported")
	request := w.submit("elif", list)
	w.refused("yusuf", http.MethodPost, "/v1/mail_approvals/"+request.ID.String()+"/approve", later, 409, "schedule.not_supported")
	if _, after := w.get("yusuf", request.ID); after.State != "pending" {
		t.Errorf("a refused approval left the request %s", after.State)
	}

	// A service's mail is about something that just happened; and whoever
	// could not cancel the mail afterwards does not schedule it.
	app := fiber.New(fiber.Config{ErrorHandler: errorHandler, StructValidator: validator.NewStructValidator()})
	auth := middlewares.NewAuthMiddleware("skynotify", claimsUserinfo(t), middlewares.AudienceOff)
	registerMailTaskRoutes(protectedAPI(app, auth, nil), auth, handlers.NewMailHandler(w.store, w.mail, w.directory))
	const key = "core:event.ticket-created:t1:v1"
	token := func(service bool, roles ...string) string {
		return bearer(t, uuid.NewString(), service, append(roles, "skynotify:access", "skynotify:mails:send")...)
	}
	for _, tc := range []struct {
		name, path, token, key string
		status                 int
		code                   string
	}{
		{"a service's scheduled mail", scheduleSinglePath, token(true), "", 409, "schedule.not_supported"},
		{"a service's scheduled mail with a key", scheduleSinglePath, token(true), key, 409, "schedule.not_supported"},
		{"a service's scheduled list send", scheduleListPath, token(true, "skynotify:mails:write"), "", 409, "schedule.not_supported"},
		{"a service's mail at once with a time and a key", "/v1/mail_tasks/single", token(true), key, 422, "schedule.wrong_endpoint"},
		{"a scheduled mail of a person who controls no send", scheduleSinglePath, token(false), "", 403, "schedule.not_allowed"},
		{"a person's scheduled mail with a key", scheduleSinglePath, token(false, "skynotify:mails:write"), key, 400, "mail_task.idempotency_key_not_allowed"},
	} {
		send := single
		if tc.path == scheduleListPath {
			send = list
		}
		if p := postMail(t, app, tc.path, tc.token, tc.key, with(send, later)); p.status != tc.status || p.error.Code != tc.code {
			t.Errorf("%s = %d %s, want %d %s", tc.name, p.status, p.raw, tc.status, tc.code)
		}
	}
	if n := w.count(`SELECT count(*) FROM mail_tasks t JOIN templates p ON p.id = t.template_id WHERE p.key = 'free.basic'`); n != 0 {
		t.Errorf("%d sends were written by refused requests", n)
	}
	if n := w.count(`SELECT count(*) FROM mail_task_idempotency_keys`); n != 0 {
		t.Errorf("%d keys were kept for refused requests", n)
	}
}

// An edit replaces the variables whole, so whoever edits reads them as they
// are, an object, and sends back every one the template uses.
func TestAnEditOfAScheduledSendKeepsItsVariables(t *testing.T) {
	w := newScheduleWorld(t)
	edit := func(task uuid.UUID) string { return "/v1/mail_tasks/" + task.String() + "/schedule" }
	variables := func(send scheduledSend) map[string]any {
		t.Helper()
		var got map[string]any
		if err := json.Unmarshal(send.Variables, &got); err != nil || got == nil {
			t.Fatalf("body_variables is %s, want an object", send.Variables)
		}
		return got
	}
	task := w.scheduleList(nil)
	want := w.listSend()["body_variables"].(map[string]any)
	if got := variables(w.read(task)); !reflect.DeepEqual(got, want) {
		t.Fatalf("the send reads %v, want %v", got, want)
	}
	var listed []scheduledSend
	if w.call("baska", http.MethodGet, "/v1/mail_tasks?status=scheduled", nil, &listed); len(listed) != 1 || !reflect.DeepEqual(variables(listed[0]), want) {
		t.Errorf("the list reads %+v", listed)
	}

	// Only the subject, and nothing: refused, and the send is as it was.
	for _, tc := range []struct {
		body    map[string]any
		missing []any
	}{
		{map[string]any{"Subject": "Yeni konu"}, []any{"BodyHtml", "Heading"}},
		{map[string]any{}, []any{"BodyHtml", "Heading", "Subject"}},
		{with(want, map[string]any{"BodyHtml": nil}), []any{"BodyHtml"}},
	} {
		params := w.refused("yusuf", http.MethodPatch, edit(task), map[string]any{"scheduled_at": at(3 * time.Hour), "body_variables": tc.body}, 400, "schedule.variables_missing")
		if !reflect.DeepEqual(params["missing"], tc.missing) {
			t.Errorf("an edit to %v misses %v, want %v", tc.body, params["missing"], tc.missing)
		}
	}
	if send := w.read(task); send.Schedule.Revision != 1 || time.Until(send.Schedule.ScheduledAt) > time.Hour || !reflect.DeepEqual(variables(send), want) {
		t.Errorf("after refused edits the send reads %+v %s", send.Schedule, send.Variables)
	}
	changed := with(want, map[string]any{"Subject": "Yeni konu"})
	var send scheduledSend
	if status, raw := w.call("yusuf", http.MethodPatch, edit(task), map[string]any{"body_variables": changed}, &send); status != fiber.StatusOK || !reflect.DeepEqual(variables(send), changed) {
		t.Errorf("the edit = %d %s", status, raw)
	}

	// A list's mail that would fail for everyone on it is refused in an edit too.
	letter := w.seedTemplate("club.letter", "Mektup", "Mektup", "<p>{{if .Kisi}}{{.Kisi.Ad}}{{end}}</p>", "x", `[]`)
	failing := w.scheduleList(map[string]any{"template_id": letter.ID, "body_variables": map[string]any{"Kisi": ""}})
	w.refused("yusuf", http.MethodPatch, edit(failing), map[string]any{"body_variables": map[string]any{"Kisi": "Elif"}}, 422, "schedule.content_invalid")
	if send := w.read(failing); send.Schedule.Revision != 1 || !reflect.DeepEqual(variables(send), map[string]any{"Kisi": ""}) {
		t.Errorf("after a refused edit the send reads %+v %s", send.Schedule, send.Variables)
	}

	// The template comes to use and require another variable: the send goes with
	// the version it was scheduled with, which does not know it.
	sensitive := w.scheduleSingle("ayse@example.com")
	later := w.seedTemplate("free.basic", "Serbest Gönderim", "{{.Subject}}", freeBasicHTML+"<p>{{.Imza}}</p>", "{{safeHTML .BodyHtml}}",
		`[{"name":"BodyHtml","reason":null},{"name":"Imza","reason":null},{"name":"Subject","reason":null}]`)
	if later.ID != w.freeBasic.ID {
		t.Fatal("the template was made anew")
	}
	if status, raw := w.call("yusuf", http.MethodPatch, edit(task), map[string]any{"body_variables": want}, &send); status != fiber.StatusOK || !reflect.DeepEqual(variables(send), want) {
		t.Errorf("the edit after the template's = %d %s", status, raw)
	}
	params := w.refused("yusuf", http.MethodPatch, edit(task), map[string]any{"body_variables": with(want, map[string]any{"Subject": ""})}, 400, "schedule.variables_missing")
	if !reflect.DeepEqual(params["missing"], []any{"Subject"}) {
		t.Errorf("an edit without the subject misses %v", params["missing"])
	}
	params = w.refused("yusuf", http.MethodPost, scheduleListPath, with(with(w.listSend(), duyuruFields), map[string]any{"scheduled_at": at(time.Hour)}), 400, "schedule.variables_missing")
	if !reflect.DeepEqual(params["missing"], []any{"Imza"}) {
		t.Errorf("a new send misses %v", params["missing"])
	}

	// The values of a sensitive send are not listed: a reader sees none.
	w.exec(`UPDATE templates SET content_sensitive = true WHERE id = $1`, w.freeBasic.ID)
	if send := w.read(sensitive); string(send.Variables) != "null" {
		t.Errorf("a sensitive send's body_variables is %s, want null", send.Variables)
	}
}

// Two people with the same send open: the second to save changed what they did
// not see, and is told so. One who names no revision writes over it.
func TestAnEditOfASendSomeoneElseEditedIsRefused(t *testing.T) {
	w := newScheduleWorld(t)
	task := w.scheduleList(nil)
	path := "/v1/mail_tasks/" + task.String() + "/schedule"
	variables := w.listSend()["body_variables"].(map[string]any)
	edit := func(subject string, revision any) map[string]any {
		body := map[string]any{"body_variables": with(variables, map[string]any{"Subject": subject})}
		if revision != nil {
			body["revision"] = revision
		}
		return body
	}
	saved := func(body map[string]any, want int) {
		t.Helper()
		var send scheduledSend
		if status, raw := w.call("yusuf", http.MethodPatch, path, body, &send); status != fiber.StatusOK || send.Schedule.Revision != want {
			t.Fatalf("the edit = %d %s, want revision %d", status, raw, want)
		}
	}
	if send := w.read(task); send.Schedule.Revision != 1 {
		t.Fatalf("a new send is at revision %d", send.Schedule.Revision)
	}
	saved(edit("Birinci", 1), 2)
	if params := w.refused("yusuf", http.MethodPatch, path, edit("İkinci", 1), 409, "schedule.changed"); params["revision"] != float64(2) {
		t.Errorf("schedule.changed params %v, want revision 2", params)
	}
	w.refused("yusuf", http.MethodPatch, path, map[string]any{"revision": 0, "scheduled_at": at(time.Hour)}, 400, "validation.error")
	if send := w.read(task); send.Schedule.Revision != 2 || !strings.Contains(string(send.Variables), "Birinci") {
		t.Errorf("after a refused edit the send reads %+v %s", send.Schedule, send.Variables)
	}
	saved(edit("İkinci", 2), 3)
	saved(edit("Sonuncu", nil), 4)
	// Nothing to change is no edit.
	saved(map[string]any{"revision": 4}, 4)
}

func TestAScheduledSendIsEditedAndCancelledUntilItGoesOut(t *testing.T) {
	w := newScheduleWorld(t)
	edit := func(task uuid.UUID) string { return "/v1/mail_tasks/" + task.String() + "/schedule" }
	cancel := func(task uuid.UUID) string { return "/v1/mail_tasks/" + task.String() + "/cancel" }
	variables := map[string]any{"Subject": "Yeni konu", "Heading": "Yeni başlık", "BodyHtml": "<p>Yeni</p>"}

	// Its time and variables change; the rest stays.
	task := w.scheduleList(nil)
	moved := at(2 * time.Hour)
	var send scheduledSend
	if status, raw := w.call("yusuf", http.MethodPatch, edit(task), map[string]any{"scheduled_at": moved, "body_variables": variables}, &send); status != fiber.StatusOK {
		t.Fatalf("the edit = %d %s", status, raw)
	}
	if want, _ := time.Parse(time.RFC3339, moved); send.Schedule == nil || !send.Schedule.ScheduledAt.Equal(want) || send.Status != "scheduled" {
		t.Fatalf("the edited send reads %+v", send)
	}
	w.elapse(task, 11*time.Minute)
	if fired := w.fire(w.first); fired != 0 {
		t.Fatal("the send went out at its old time")
	}
	w.refused("yusuf", http.MethodPatch, edit(task), map[string]any{"scheduled_at": at(time.Minute)}, 400, "schedule.too_soon")
	w.refused("baska", http.MethodPatch, edit(task), map[string]any{"body_variables": variables}, 403, "server.forbidden")
	w.elapse(task, 107*time.Minute+30*time.Second)
	w.refused("yusuf", http.MethodPatch, edit(task), map[string]any{"scheduled_at": at(time.Hour)}, 409, "schedule.firing_soon")
	w.elapse(task, 2*time.Minute)
	if fired := w.fire(w.first); fired != 1 || w.queuedRows(task)["ayse@example.com"].Subject != "Yeni konu" {
		t.Fatalf("%d sends fired, to Ayşe %q", fired, w.queuedRows(task)["ayse@example.com"].Subject)
	}
	w.refused("yusuf", http.MethodPatch, edit(task), map[string]any{"scheduled_at": at(time.Hour)}, 409, "schedule.not_scheduled")
	if kinds := w.kinds(task); !slices.Equal(kinds, []string{"created", "scheduled", "rescheduled", "fired", "queued"}) {
		t.Errorf("events %v", kinds)
	}

	// Cancelled, a single mail too, it never goes out.
	for _, task := range []uuid.UUID{w.scheduleList(nil), w.scheduleSingle("ayse@example.com")} {
		w.refused("yusuf", http.MethodPost, "/v1/mail_tasks/"+task.String()+"/pause", nil, 409, "mail_task.not_started")
		w.refused("baska", http.MethodPost, cancel(task), nil, 403, "server.forbidden")
		var cancelled scheduledSend
		if status, raw := w.call("yusuf", http.MethodPost, cancel(task), nil, &cancelled); status != fiber.StatusOK || cancelled.CancelledAt == nil ||
			cancelled.Schedule.State != "cancelled" || cancelled.Status != "cancelled" {
			t.Fatalf("the cancel = %d %s", status, raw)
		}
		if status, raw := w.call("yusuf", http.MethodPost, cancel(task), nil, nil); status != fiber.StatusOK {
			t.Errorf("cancelling it again = %d %s", status, raw)
		}
		w.elapse(task, time.Hour)
		if fired := w.fire(w.first); fired != 0 || len(w.queuedRows(task)) != 0 {
			t.Error("a cancelled send went out")
		}
		w.refused("yusuf", http.MethodPatch, edit(task), map[string]any{"scheduled_at": at(time.Hour)}, 409, "schedule.not_scheduled")
	}

	// Nothing went wrong with them: they are no failed sends, in the summary
	// or in the list.
	var summary struct {
		SendCounts map[string]int `json:"send_counts"`
	}
	if status, raw := w.call("baska", http.MethodGet, "/v1/mail_tasks/summary", nil, &summary); status != fiber.StatusOK || summary.SendCounts["cancelled"] != 2 || summary.SendCounts["failed"] != 0 {
		t.Errorf("the summary = %d %s, want 2 cancelled sends and none failed", status, raw)
	}
	for status, want := range map[string]int{"cancelled": 2, "failed": 0} {
		var found []scheduledSend
		if code, raw := w.call("baska", http.MethodGet, "/v1/mail_tasks?status="+status, nil, &found); code != fiber.StatusOK || len(found) != want {
			t.Errorf("the %s sends = %d %s, want %d", status, code, raw, want)
		}
	}

	// While it goes out it is neither.
	task = w.scheduleSingle("ayse@example.com")
	w.elapse(task, 11*time.Minute)
	w.kc.set(func(k *scheduleKeycloak) {
		k.onUser = func() {
			w.refused("yusuf", http.MethodPost, cancel(task), nil, 409, "schedule.firing")
			w.refused("yusuf", http.MethodPatch, edit(task), map[string]any{"scheduled_at": at(time.Hour)}, 409, "schedule.firing")
		}
	})
	if fired := w.fire(w.first); fired != 1 || len(w.queuedRows(task)) != 1 {
		t.Errorf("%d sends fired beside a refused cancel", fired)
	}
	w.kc.set(func(k *scheduleKeycloak) { k.onUser = nil })

	// The person a single mail is for is on the send until it goes out.
	task = w.scheduleSingle("ayse@example.com")
	if to := w.read(task).Audience.RecipientEmail; to == nil || *to != "ayse@example.com" {
		t.Errorf("the scheduled mail names %v", to)
	}
	var found []scheduledSend
	if w.call("baska", http.MethodGet, "/v1/mail_tasks?q=ayse@example.com&status=scheduled", nil, &found); len(found) != 1 || found[0].ID != task {
		t.Errorf("the search finds %d scheduled sends to her, want 1", len(found))
	}
}
