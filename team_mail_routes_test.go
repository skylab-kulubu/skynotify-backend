package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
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
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/internal/teams"
	"github.com/skylab-kulubu/skynotify-backend/internal/unsubscribe"
	"github.com/skylab-kulubu/skynotify-backend/pkg/validator"
)

// Team mail through Mail onayı (ADR-0067) on the real stores and queue, with core's
// leadership, core's preferences and Keycloak stood in for.

// The Teams: WEBLAB and its Sub-team FRONTEND, ALGOLAB, a Team nobody here
// leads, and WEBLAB's Leader group.
var (
	teamWeblab   = uuid.MustParse("10000000-0000-4000-8000-000000000001")
	teamFrontend = uuid.MustParse("10000000-0000-4000-8000-000000000002")
	teamAlgolab  = uuid.MustParse("10000000-0000-4000-8000-000000000003")
	teamOther    = uuid.MustParse("10000000-0000-4000-8000-000000000004")
	teamLeaders  = uuid.MustParse("10000000-0000-4000-8000-000000000005")
)

var (
	weblab   = teams.Team{ID: teamWeblab, Path: "/UYELER/ARGE/WEBLAB", Code: "WEBLAB"}
	frontend = teams.Team{ID: teamFrontend, Path: "/UYELER/ARGE/WEBLAB/FRONTEND", Code: "FRONTEND"}
	algolab  = teams.Team{ID: teamAlgolab, Path: "/UYELER/ARGE/ALGOLAB", Code: "ALGOLAB"}
)

// The people: lider leads WEBLAB (and so FRONTEND) and ALGOLAB without any
// SkyNotify role; kaptan leads WEBLAB with skynotify:access and
// skynotify:templates:read; the members are ayse, mehmet and zeynep.
var (
	lider  = approvalPerson{"20000000-0000-4000-8000-000000000001", "Lider Rolsüz", "lider@yildizskylab.com", []string{}}
	kaptan = approvalPerson{"20000000-0000-4000-8000-000000000002", "Kaptan Rollü", "kaptan@yildizskylab.com",
		[]string{"skynotify:access", "skynotify:templates:read"}}
	ayse   = approvalPerson{"20000000-0000-4000-8000-000000000003", "Ayşe Kaya", "ayse@example.com", nil}
	mehmet = approvalPerson{"20000000-0000-4000-8000-000000000004", "Mehmet Demir", "mehmet@example.com", nil}
	zeynep = approvalPerson{"20000000-0000-4000-8000-000000000005", "Zeynep Ak", "zeynep@example.com", nil}
)

// teamVerdicts is core's recipients:resolve per category: a sub listed under
// a category turned it off; everyone else is allowed.
type teamVerdicts struct {
	mu  sync.Mutex
	off map[string][]string
	// asked, when set, runs once as core is asked next.
	asked func()
}

func (v *teamVerdicts) Resolve(_ context.Context, category string, recipients []consent.Recipient) ([]consent.Result, error) {
	v.mu.Lock()
	asked := v.asked
	v.asked = nil
	v.mu.Unlock()
	if asked != nil {
		asked()
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	results := make([]consent.Result, len(recipients))
	for i, r := range recipients {
		if slices.Contains(v.off[category], r.Sub) {
			results[i] = consent.Result{Matched: true, Reason: consent.ReasonOptedOut}
			continue
		}
		results[i] = consent.Result{Matched: true, Allowed: true, UnsubscribeURL: "https://api.example.org/v1/communication-preferences/unsubscribe?t=x"}
	}
	return results, nil
}

type teamWorld struct {
	*approvalWorld
	leaders  *chainLeaders
	verdicts *teamVerdicts
}

// liderRollu is lider as they were when they held SkyNotify's roles; sablonsuz
// leads WEBLAB with skynotify:access and nothing else.
var (
	liderRollu = approvalPerson{lider.sub, lider.name, lider.email, []string{"skynotify:access", "skynotify:templates:read", "skynotify:lists:read"}}
	sablonsuz  = approvalPerson{"20000000-0000-4000-8000-000000000006", "Şablonsuz Lider", "sablonsuz@yildizskylab.com", []string{"skynotify:access"}}
)

// digerLider leads ALGOLAB and ayse nothing, neither with a role.
var digerLider = approvalPerson{"20000000-0000-4000-8000-000000000007", "Diğer Lider", "diger@yildizskylab.com", []string{}}

var teamPeople = map[string]approvalPerson{"lider": lider, "kaptan": kaptan, "lider-rollu": liderRollu, "sablonsuz": sablonsuz,
	"diger-lider": digerLider, "ayse": ayse}

func newTeamWorld(t *testing.T) *teamWorld {
	t.Helper()
	return newTeamWorldWith(t, handlers.MailApprovalOptions{})
}

// newTeamWorldWith is a team world whose handler has opts beside its own.
func newTeamWorldWith(t *testing.T, opts handlers.MailApprovalOptions) *teamWorld {
	t.Helper()
	ring, err := unsubscribe.NewRing(1, map[byte][]byte{1: bytes.Repeat([]byte("k"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	verdicts := &teamVerdicts{off: map[string][]string{}}
	gate := mailer.PreferenceGate{On: true, Core: verdicts, Links: unsubscribe.Config{On: true, BaseURL: "https://api.example.org/api/skynotify", Ring: ring}}
	w := newApprovalWorldWithPool(t, 0, purposesOn(), mailer.WithPreferenceGate(gate))
	leaders := &chainLeaders{led: map[string][]teams.Team{
		lider.sub:      {algolab, weblab, frontend},
		kaptan.sub:     {weblab, frontend},
		sablonsuz.sub:  {weblab},
		digerLider.sub: {algolab},
	}}
	w.directory.groups[teamWeblab.String()] = []*gocloak.User{ayse.user(), mehmet.user(), lider.user()}
	w.directory.groups[teamFrontend.String()] = []*gocloak.User{ayse.user()}
	w.directory.groups[teamAlgolab.String()] = []*gocloak.User{ayse.user(), zeynep.user()}
	w.directory.groups[teamOther.String()] = []*gocloak.User{zeynep.user()}
	w.directory.groups[teamLeaders.String()] = []*gocloak.User{lider.user()}

	opts.ClientID, opts.UIURL, opts.Now, opts.Teams = "skynotify", "https://notify.yildizskylab.com/", w.now, leaders
	w.handler = handlers.NewMailApprovalHandler(w.store, w.mail, w.directory, opts)
	w.app = teamApp(t, w.handler, leaders)
	return &teamWorld{approvalWorld: w, leaders: leaders, verdicts: verdicts}
}

// teamApp serves handler's routes as registerTeamMailRoutes and the approval
// routes do, past the token.
func teamApp(t *testing.T, handler handlers.MailApprovalHandler, leaders teams.Reader) *fiber.App {
	t.Helper()
	app := fiber.New(fiber.Config{ErrorHandler: errorHandler, StructValidator: validator.NewStructValidator()})
	app.Use(func(c fiber.Ctx) error {
		person, ok := teamPeople[c.Get("X-Test-User")]
		if !ok {
			person, ok = approvalPeople[c.Get("X-Test-User")]
		}
		if !ok {
			t.Fatalf("no test user %q", c.Get("X-Test-User"))
		}
		c.Locals("user_id", person.sub)
		c.Locals("user_name", person.name)
		c.Locals("user_email", person.email)
		c.Locals("roles", person.roles)
		return c.Next()
	})
	// Team mail's chain as registerTeamMailRoutes has it, past the token.
	seat := middlewares.RequireAccessOrTeamLeader(leaders)
	app.Post("/v1/mail_approvals", seat, handler.Submit)
	app.Get("/v1/mail_approvals/:id", seat, handler.Get)
	app.Post("/v1/mail_approvals/:id/resubmit", seat, handler.Resubmit)
	app.Post("/v1/mail_approvals/:id/accept", seat, handler.Accept)
	app.Post("/v1/mail_approvals/:id/cancel", seat, handler.Cancel)
	app.Post("/v1/mail_approvals/:id/withdraw", seat, handler.Withdraw)
	auth := middlewares.NewAuthMiddleware("skynotify", "http://keycloak.invalid/realms/skylab", middlewares.AudienceOff)
	api := app.Group("/v1")
	api.Use(auth.RequireAnyPermission("skynotify:access"))
	registerMailApprovalRoutes(api, auth, handler)
	return app
}

func (w *teamWorld) teamSend(ids ...uuid.UUID) map[string]any {
	send := w.listSend()
	delete(send, "mail_list_id")
	send["team_ids"] = ids
	send["commercial_content_absent"] = true
	return send
}

func (w *teamWorld) submitAs(who string, send map[string]any) (int, approvalAnswer, apiError) {
	w.t.Helper()
	var answer approvalAnswer
	status, raw := w.call(who, fiber.MethodPost, "/v1/mail_approvals", send, &answer)
	var failure apiError
	if status >= 300 {
		_ = json.Unmarshal(raw, &failure)
	}
	return status, answer, failure
}

type teamAnswer struct {
	TeamIDs  []uuid.UUID `json:"team_ids"`
	Purpose  *string     `json:"purpose"`
	Category *string     `json:"category"`
}

func (w *teamWorld) teamsOf(id uuid.UUID) teamAnswer {
	w.t.Helper()
	var answer teamAnswer
	if status, raw := w.call("yusuf", fiber.MethodGet, "/v1/mail_approvals/"+id.String(), nil, &answer); status != fiber.StatusOK {
		w.t.Fatalf("get: %d %s", status, raw)
	}
	return answer
}

// A Leader without any SkyNotify role submits the free announcement to Teams
// they lead: a picked Sub-team of a picked Team drops, the rest are in path
// order, the purpose is duyuru with the first Team's category. Another Team,
// a Leader group, another template, another purpose or category, or a list
// is refused; core not answering is 503.
func TestALeaderSubmitsTeamMail(t *testing.T) {
	w := newTeamWorld(t)

	status, answer, failure := w.submitAs("lider", w.teamSend(teamFrontend, teamWeblab, teamAlgolab))
	if status != fiber.StatusCreated {
		t.Fatalf("submit = %d %+v", status, failure)
	}
	got := w.teamsOf(answer.ID)
	if !slices.Equal(got.TeamIDs, []uuid.UUID{teamAlgolab, teamWeblab}) {
		t.Fatalf("team_ids = %v, want ALGOLAB then WEBLAB, FRONTEND dropped", got.TeamIDs)
	}
	if got.Purpose == nil || *got.Purpose != "duyuru" || got.Category == nil || *got.Category != "team:"+teamAlgolab.String()+":duyuru" {
		t.Fatalf("purpose %v category %v", got.Purpose, got.Category)
	}
	if answer.Audience.MailListID == nil || *answer.Audience.MailListID != teamAlgolab {
		t.Fatalf("audience = %+v", answer.Audience)
	}
	if answer.RecipientCount == nil || *answer.RecipientCount != 4 {
		t.Fatalf("recipient_count = %v, want 4 (each person once)", answer.RecipientCount)
	}

	for name, tc := range map[string]struct {
		who    string
		send   map[string]any
		status int
		code   string
	}{
		"a Team not led":    {"lider", w.teamSend(teamOther), fiber.StatusForbidden, "team_mail.not_leader"},
		"a Leader group":    {"lider", w.teamSend(teamLeaders), fiber.StatusForbidden, "team_mail.not_leader"},
		"another template":  {"lider", with(w.teamSend(teamWeblab), map[string]any{"template_id": w.requested.ID}), fiber.StatusForbidden, "team_mail.free_announcement_only"},
		"club category":     {"lider", with(w.teamSend(teamWeblab), map[string]any{"purpose": "duyuru", "category": "club:duyuru"}), fiber.StatusBadRequest, "team_mail.purpose_fixed"},
		"islem":             {"lider", with(w.teamSend(teamWeblab), map[string]any{"purpose": "islem", "transactional_statement": true}), fiber.StatusBadRequest, "team_mail.purpose_fixed"},
		"promotional":       {"lider", with(w.teamSend(teamWeblab), map[string]any{"commercial_content_absent": false}), fiber.StatusBadRequest, "mail_task.commercial_content_not_allowed"},
		"a list":            {"lider", w.listSend(), fiber.StatusForbidden, "server.forbidden"},
		"a team and a list": {"kaptan", with(w.teamSend(teamWeblab), map[string]any{"mail_list_id": w.list.ID}), fiber.StatusBadRequest, "validation.error"},
	} {
		t.Run(name, func(t *testing.T) {
			status, _, failure := w.submitAs(tc.who, tc.send)
			if status != tc.status || failure.Code != tc.code {
				t.Fatalf("= %d %s, want %d %s", status, failure.Code, tc.status, tc.code)
			}
		})
	}

	// Its own category of a picked Team is accepted; a Leader with
	// skynotify:templates:read may send another template, without the list
	// read role.
	if status, _, failure := w.submitAs("lider", with(w.teamSend(teamWeblab), map[string]any{"purpose": "duyuru", "category": "team:" + teamWeblab.String() + ":duyuru"})); status != fiber.StatusCreated {
		t.Fatalf("own category = %d %+v", status, failure)
	}
	other := w.seedTemplate("club.news", "Haber", "{{.Subject}}", "<p>{{.Subject}}</p>", "{{.Subject}}", `[]`)
	if status, _, failure := w.submitAs("kaptan", with(w.teamSend(teamFrontend), map[string]any{"template_id": other.ID, "body_variables": map[string]any{"Subject": "x"}})); status != fiber.StatusCreated {
		t.Fatalf("kaptan, another template = %d %+v", status, failure)
	}

	w.leaders.err = errors.New("core down")
	if status, _, failure := w.submitAs("kaptan", w.teamSend(teamWeblab)); status != fiber.StatusServiceUnavailable || failure.Code != "team_mail.leadership_unavailable" {
		t.Fatalf("core down = %d %s", status, failure.Code)
	}
}

// Approved, each Team is its own send with its own category, and a person in
// two picked Teams gets one mail: from the first Team in path order whose
// category they have not turned off.
func TestApprovedTeamMailIsOneSendPerTeamAndOneMailPerPerson(t *testing.T) {
	w := newTeamWorld(t)
	// Ayşe, in ALGOLAB and WEBLAB, turned ALGOLAB's category off.
	w.verdicts.off["team:"+teamAlgolab.String()+":duyuru"] = []string{ayse.sub}

	_, request, _ := w.submitAs("lider", w.teamSend(teamWeblab, teamAlgolab))
	status, approved, failure := w.act("yusuf", request.ID, "approve", nil)
	if status != fiber.StatusOK || approved.State != "approved" || len(approved.TaskIDs) != 2 {
		t.Fatalf("approve = %d %s %v %+v", status, approved.State, approved.TaskIDs, failure)
	}
	sent := w.mail.of(w.freeBasic.ID)
	if len(sent) < 2 {
		t.Fatalf("sends = %+v", sent)
	}
	byTeam := map[uuid.UUID][]string{}
	for _, s := range sent {
		if s.kind == "group" && s.mailListID != nil {
			to := append([]string{}, s.recipients...)
			slices.Sort(to)
			byTeam[*s.mailListID] = to
		}
	}
	// ALGOLAB first: Zeynep, and Ayşe, who turned it off, is not there;
	// WEBLAB: Ayşe (from here), Mehmet, the Leader.
	if !slices.Equal(byTeam[teamAlgolab], []string{"zeynep@example.com"}) ||
		!slices.Equal(byTeam[teamWeblab], []string{"ayse@example.com", "lider@yildizskylab.com", "mehmet@example.com"}) {
		t.Fatalf("by team = %v", byTeam)
	}
	for _, task := range approved.TaskIDs {
		var list uuid.UUID
		var category string
		if err := w.store.Conn.QueryRow(context.Background(), `SELECT mail_list_id, category FROM mail_tasks WHERE id = $1`, task).Scan(&list, &category); err != nil {
			t.Fatal(err)
		}
		if category != "team:"+list.String()+":duyuru" {
			t.Errorf("send to %s has category %s", list, category)
		}
	}
	// Each send says it is Team mail; one to a Team's group that no Team
	// request made does not, though the rest of it reads the same.
	var toGroup uuid.UUID
	if err := w.store.Conn.QueryRow(context.Background(), `INSERT INTO mail_tasks (sent_by, template_id, mail_list_id, body_variables, purpose, category)
		SELECT sent_by, template_id, mail_list_id, body_variables, purpose, category FROM mail_tasks WHERE id = $1 RETURNING id`, approved.TaskIDs[0]).Scan(&toGroup); err != nil {
		t.Fatal(err)
	}
	for _, id := range append(slices.Clone(approved.TaskIDs), toGroup) {
		want := id != toGroup
		sends, err := w.store.ListMailTaskSends(context.Background(), database.ListMailTaskSendsParams{TaskID: &id, Limit: 1})
		if err != nil || len(sends) != 1 || sends[0].TeamMail != want {
			t.Errorf("send %s: %+v (%v), want team_mail %v", id, sends, err, want)
		}
		sorted, err := w.store.ListMailTaskSendsSorted(context.Background(), database.ListMailTaskSendsSortedParams{TaskID: &id, Limit: 1, Ascending: true})
		if err != nil || len(sorted) != 1 || sorted[0].TeamMail != want {
			t.Errorf("send %s, sorted: %+v (%v), want team_mail %v", id, sorted, err, want)
		}
	}
	// The API says so on the send's page and in the list.
	auth := middlewares.NewAuthMiddleware("skynotify", "http://keycloak.invalid/realms/skylab", middlewares.AudienceOff)
	sends := fiber.New(fiber.Config{ErrorHandler: errorHandler})
	api := sends.Group("/v1", func(c fiber.Ctx) error {
		c.Locals("roles", []string{"skynotify:access", "skynotify:mails:read"})
		return c.Next()
	})
	registerMailTaskRoutes(api, auth, handlers.NewMailHandler(w.store, w.mail, w.directory))
	read := func(path string, into any) {
		t.Helper()
		response, err := sends.Test(httptest.NewRequest("GET", path, nil), fiber.TestConfig{Timeout: 30 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(response.Body)
		if response.StatusCode != fiber.StatusOK {
			t.Fatalf("%s = %d %s", path, response.StatusCode, raw)
		}
		if err := json.Unmarshal(raw, into); err != nil {
			t.Fatal(err)
		}
	}
	type sendSays struct {
		ID       uuid.UUID `json:"id"`
		TeamMail *bool     `json:"team_mail"`
	}
	var list []sendSays
	read("/v1/mail_tasks?_start=0&_end=50", &list)
	for _, id := range append(slices.Clone(approved.TaskIDs), toGroup) {
		var page sendSays
		read("/v1/mail_tasks/"+id.String(), &page)
		row := list[slices.IndexFunc(list, func(s sendSays) bool { return s.ID == id })]
		for where, says := range map[string]*bool{"page": page.TeamMail, "list": row.TeamMail} {
			if says == nil || *says != (id != toGroup) {
				t.Errorf("send %s, %s: team_mail %v, want %v", id, where, says, id != toGroup)
			}
		}
	}

	// Ayşe turned both off: she is in the first Team's send, skipped there.
	w2 := newTeamWorld(t)
	w2.verdicts.off["team:"+teamAlgolab.String()+":duyuru"] = []string{ayse.sub}
	w2.verdicts.off["team:"+teamWeblab.String()+":duyuru"] = []string{ayse.sub}
	_, request, _ = w2.submitAs("lider", w2.teamSend(teamWeblab, teamAlgolab))
	if status, approved, failure = w2.act("yusuf", request.ID, "approve", nil); status != fiber.StatusOK {
		t.Fatalf("approve = %d %+v", status, failure)
	}
	if st, why, _ := w2.queueRow(approved.TaskIDs[0], "ayse@example.com"); st != "failed" || why != "preference: opted_out" {
		t.Fatalf("Ayşe in ALGOLAB's send: %s %q", st, why)
	}
	var rows int
	if err := w2.store.Conn.QueryRow(context.Background(), `SELECT count(*) FROM mail_queue WHERE recipient_email = 'ayse@example.com'`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("Ayşe's rows = %d (%v), want 1", rows, err)
	}
}

// Leadership is asked again at the approval: a Team led no more is dropped
// and recorded, the rest go; none led is a rejection with the reason; core
// not answering leaves the request pending.
func TestTeamLeadershipIsCheckedAgainAtTheApproval(t *testing.T) {
	w := newTeamWorld(t)
	_, request, _ := w.submitAs("lider", w.teamSend(teamWeblab, teamAlgolab))

	w.leaders.err = errors.New("core down")
	if status, _, failure := w.act("yusuf", request.ID, "approve", nil); status != fiber.StatusServiceUnavailable || failure.Code != "team_mail.leadership_unavailable" {
		t.Fatalf("core down = %d %s", status, failure.Code)
	}
	if _, after := w.get("yusuf", request.ID); after.State != "pending" {
		t.Fatalf("after core down: %s, want pending", after.State)
	}
	w.leaders.err = nil

	w.leaders.led[lider.sub] = []teams.Team{weblab, frontend}
	status, approved, failure := w.act("yusuf", request.ID, "approve", nil)
	if status != fiber.StatusOK || approved.State != "approved" || len(approved.TaskIDs) != 1 {
		t.Fatalf("approve = %d %s %v %+v", status, approved.State, approved.TaskIDs, failure)
	}
	if got := w.teamsOf(request.ID); !slices.Equal(got.TeamIDs, []uuid.UUID{teamWeblab}) || *got.Category != "team:"+teamWeblab.String()+":duyuru" {
		t.Fatalf("after the drop: %+v", got)
	}
	if approved.kinds() != "submitted,edited,approved" {
		t.Fatalf("history = %s", approved.kinds())
	}
	edit := approved.History[1]
	if edit.Note == nil || len(edit.Changes) != 1 || edit.Changes[0].Field != "audience" {
		t.Fatalf("the drop's record = %+v", edit)
	}

	_, second, _ := w.submitAs("lider", w.teamSend(teamWeblab))
	w.leaders.led[lider.sub] = nil
	status, _, failure = w.act("yusuf", second.ID, "approve", nil)
	if status != fiber.StatusConflict || failure.Code != "mail_approval.team_leadership_lost" {
		t.Fatalf("none led = %d %s", status, failure.Code)
	}
	_, after := w.get("yusuf", second.ID)
	if after.State != "rejected" || after.LastEvent == nil || after.LastEvent.Note == nil || len(after.TaskIDs) != 0 {
		t.Fatalf("after none led: %s %+v", after.State, after.LastEvent)
	}

	// Resubmitting, the Leader who lost the Team cannot.
	if status, raw := w.call("lider", fiber.MethodPost, "/v1/mail_approvals/"+second.ID.String()+"/resubmit", w.teamSend(teamWeblab), nil); status != fiber.StatusForbidden {
		t.Fatalf("resubmit, led no more = %d %s", status, raw)
	}
	w.leaders.led[lider.sub] = []teams.Team{weblab}
	if status, raw := w.call("lider", fiber.MethodPost, "/v1/mail_approvals/"+second.ID.String()+"/resubmit", w.teamSend(teamWeblab), nil); status != fiber.StatusOK {
		t.Fatalf("resubmit, led again = %d %s", status, raw)
	}
}

// The free announcement needs no template read role in Team mail, whoever
// sends it; another template still does, with skynotify:access too.
func TestTheFreeAnnouncementNeedsNoTemplateRoleInTeamMail(t *testing.T) {
	w := newTeamWorld(t)
	if status, _, failure := w.submitAs("sablonsuz", w.teamSend(teamWeblab)); status != fiber.StatusCreated {
		t.Fatalf("free announcement = %d %+v", status, failure)
	}
	other := w.seedTemplate("club.news", "Haber", "{{.Subject}}", "<p>{{.Subject}}</p>", "{{.Subject}}", `[]`)
	status, _, failure := w.submitAs("sablonsuz", with(w.teamSend(teamWeblab), map[string]any{"template_id": other.ID, "body_variables": map[string]any{"Subject": "x"}}))
	if status != fiber.StatusForbidden || failure.Code != "server.forbidden" {
		t.Fatalf("another template = %d %+v", status, failure)
	}
	// Not Team mail: the rule of before.
	if status, _, failure := w.submitAs("sablonsuz", w.listSend()); status != fiber.StatusForbidden {
		t.Fatalf("a list = %d %+v", status, failure)
	}
}

// A Leader without skynotify:access sends nothing but Team mail: their own
// request from before, to a list, returned to them, they cannot accept.
func TestALeaderWithoutRolesCannotSendTheirOldListRequest(t *testing.T) {
	w := newTeamWorld(t)
	_, old, failure := w.submitAs("lider-rollu", w.listSend())
	if old.ID == uuid.Nil {
		t.Fatalf("submit = %+v", failure)
	}
	edit := map[string]any{"Subject": "Yeni konu", "Heading": "Yeni", "BodyHtml": "<p>Yeni</p>"}
	if status, _, failure := w.act("fatih", old.ID, "return", map[string]any{"body_variables": edit}); status != fiber.StatusOK {
		t.Fatalf("return = %d %+v", status, failure)
	}
	status, _, failure := w.act("lider", old.ID, "accept", nil)
	if status != fiber.StatusForbidden || failure.Code != "server.forbidden" {
		t.Fatalf("accept without roles = %d %+v", status, failure)
	}
	if _, after := w.get("yusuf", old.ID); after.State != "returned" || len(after.TaskIDs) != 0 {
		t.Fatalf("after: %s %v", after.State, after.TaskIDs)
	}
	if status, _, failure := w.act("lider-rollu", old.ID, "accept", nil); status != fiber.StatusOK {
		t.Fatalf("accept with roles = %d %+v", status, failure)
	}
}

// A Team gone from Keycloak before the approval is dropped and said so; the
// rest go.
func TestATeamGoneFromKeycloakIsDroppedAtTheApproval(t *testing.T) {
	w := newTeamWorld(t)
	_, request, _ := w.submitAs("lider", w.teamSend(teamWeblab, teamAlgolab))
	delete(w.directory.groups, teamAlgolab.String())
	status, approved, failure := w.act("yusuf", request.ID, "approve", nil)
	if status != fiber.StatusOK || approved.State != "approved" || len(approved.TaskIDs) != 1 {
		t.Fatalf("approve = %d %s %v %+v", status, approved.State, approved.TaskIDs, failure)
	}
	if approved.kinds() != "submitted,edited,approved" || approved.History[1].Note == nil {
		t.Fatalf("history = %s", approved.kinds())
	}
	if got := w.teamsOf(request.ID); !slices.Equal(got.TeamIDs, []uuid.UUID{teamWeblab}) {
		t.Fatalf("team_ids = %v", got.TeamIDs)
	}
}

// Approving an approved request again sends nothing and does not ask core:
// core down, it still answers 200.
func TestApprovingApprovedTeamMailAgainAsksNothing(t *testing.T) {
	w := newTeamWorld(t)
	_, request, _ := w.submitAs("lider", w.teamSend(teamWeblab))
	if status, _, failure := w.act("yusuf", request.ID, "approve", nil); status != fiber.StatusOK {
		t.Fatalf("approve = %d %+v", status, failure)
	}
	w.leaders.err = errors.New("core down")
	calls := w.leaders.calls
	status, again, failure := w.act("yusuf", request.ID, "approve", nil)
	if status != fiber.StatusOK || again.State != "approved" || len(again.TaskIDs) != 1 {
		t.Fatalf("approve again = %d %s %v %+v", status, again.State, again.TaskIDs, failure)
	}
	if w.leaders.calls != calls {
		t.Fatal("core was asked approving an approved request")
	}
}

// A Leader without roles reads what came of their own Team mail, counts only,
// while core says they lead the Teams it went to; the opens and clicks of
// fewer than ten tracked people are withheld from them and from no one else.
func TestALeaderReadsWhatCameOfTheirOwnTeamMail(t *testing.T) {
	w := newTeamWorld(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := w.store.Conn.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	var members []*gocloak.User
	for i := range 12 {
		members = append(members, approvalPerson{uuid.NewString(), fmt.Sprintf("Alıcı No%02d", i), fmt.Sprintf("alici%02d@example.com", i), nil}.user())
	}
	w.directory.groups[teamWeblab.String()] = members

	_, request, _ := w.submitAs("lider", w.teamSend(teamWeblab))
	path := "/v1/mail_approvals/" + request.ID.String()
	status, approved, failure := w.act("yusuf", request.ID, "approve", nil)
	if status != fiber.StatusOK || len(approved.TaskIDs) != 1 {
		t.Fatalf("approve = %d %v %+v", status, approved.TaskIDs, failure)
	}
	task := approved.TaskIDs[0]

	// expect compares the result who reads, inbox apart; "" is none.
	expect := func(stage, who, want string) {
		t.Helper()
		var answer struct {
			Result map[string]any `json:"result"`
		}
		status, raw := w.call(who, fiber.MethodGet, path, nil, &answer)
		if status != fiber.StatusOK {
			t.Fatalf("%s, %s: %d %s", stage, who, status, raw)
		}
		if who == "lider" && (strings.Contains(string(raw), "Alıcı No") || strings.Contains(string(raw), "alici")) {
			t.Errorf("%s: the answer names a recipient: %s", stage, raw)
		}
		delete(answer.Result, "inbox")
		var wanted map[string]any
		if want != "" {
			if err := json.Unmarshal([]byte(want), &wanted); err != nil {
				t.Fatal(err)
			}
		}
		if !reflect.DeepEqual(answer.Result, wanted) {
			t.Errorf("%s, %s: result %v, want %v", stage, who, answer.Result, wanted)
		}
	}

	expect("queued", "lider", `{"sent":0,"skipped":0,"failed":0,"pending":12,"undelivered":null,"returned":null,"tracking":null,"tracking_withheld":false}`)

	// Ten of them tracked: seven opened it, one of those clicked, one mail
	// came back.
	exec(`INSERT INTO mail_bounce_reader_state (mailbox, mode, last_read_at, records_since) VALUES ('bilgi@bildirim.example.org', 'on', now(), now() - interval '200 days')`)
	exec(`UPDATE mail_tasks SET tracking_requested = true WHERE id = $1`, task)
	exec(`UPDATE mail_queue SET status = 'sent', sent_at = now() - interval '1 hour' WHERE task_id = $1`, task)
	exec(`UPDATE mail_queue SET tracking_token = decode(md5(id::text), 'hex'), tracking_skip_reason = NULL WHERE task_id = $1 AND recipient_email < 'alici10'`, task)
	exec(`INSERT INTO mail_task_links (task_id, link_token, url, position, role) VALUES ($1, decode('0101010101010101', 'hex'), 'https://yildizskylab.com/', 0, 'content')`, task)
	exec(`INSERT INTO mail_tracking_events (queue_id, task_id, kind, link_id, source_class, automated_likely, classifier_version)
		SELECT q.id, q.task_id, 'open', NULL, 'browser', false, 1 FROM mail_queue q WHERE q.task_id = $1 AND q.recipient_email < 'alici07'
		UNION ALL
		SELECT q.id, q.task_id, 'click', l.id, 'browser', false, 1 FROM mail_queue q JOIN mail_task_links l ON l.task_id = q.task_id WHERE q.task_id = $1 AND q.recipient_email < 'alici01'`, task)
	exec(`INSERT INTO mail_bounces (queue_id, source, kind, action, status, smtp_code, recipient_matched, ndr_id_sha256, received_at)
		SELECT id, 'dsn', 'hard', 'failed', '5.1.10', 550, true, encode(sha256(id::text::bytea), 'hex'), now() FROM mail_queue WHERE task_id = $1 AND recipient_email LIKE 'alici11%'`, task)
	ten := `{"sent":12,"skipped":0,"failed":0,"pending":0,"undelivered":1,"returned":1,"tracking":{"tracked_recipients":10,"opened":7,"clicked":1},"tracking_withheld":false}`
	expect("ten tracked", "lider", ten)

	// The ten are who the mail went out to and are still tracked, as in a News
	// record's results: with one of them not so, the Leader reads none, and
	// whoever may read every send what they did.
	few := `"tracking":null,"tracking_withheld":true}`
	everyone := `"tracking":{"tracked_recipients":10,"opened":7,"clicked":1},"tracking_withheld":false}`
	restore := func() {
		exec(`UPDATE mail_queue SET status = 'sent', tracking_disabled_at = NULL, tracking_token = CASE WHEN recipient_email < 'alici10' THEN decode(md5(id::text), 'hex') END WHERE task_id = $1`, task)
	}
	for _, stage := range []struct{ name, sql, counts string }{
		{"one failed", `UPDATE mail_queue SET status = 'failed' WHERE task_id = $1 AND recipient_email LIKE 'alici09%'`,
			`{"sent":11,"skipped":0,"failed":1,"pending":0,"undelivered":1,"returned":1,`},
		{"one waits", `UPDATE mail_queue SET status = 'pending' WHERE task_id = $1 AND recipient_email LIKE 'alici09%'`,
			`{"sent":11,"skipped":0,"failed":0,"pending":1,"undelivered":1,"returned":1,`},
		{"four never went out", `UPDATE mail_queue SET status = 'failed' WHERE task_id = $1 AND recipient_email BETWEEN 'alici06' AND 'alici10'`,
			`{"sent":8,"skipped":0,"failed":4,"pending":0,"undelivered":1,"returned":1,`},
		{"one erased since", `UPDATE mail_queue SET tracking_disabled_at = now(), tracking_token = NULL WHERE task_id = $1 AND recipient_email LIKE 'alici09%'`,
			`{"sent":12,"skipped":0,"failed":0,"pending":0,"undelivered":1,"returned":1,`},
	} {
		exec(stage.sql, task)
		expect(stage.name, "lider", stage.counts+few)
		expect(stage.name, "dk", stage.counts+everyone)
		restore()
	}
	expect("ten again", "lider", ten)

	// All twelve tracked and one closed since: the Leader reads eleven.
	exec(`UPDATE mail_queue SET tracking_token = decode(md5(id::text), 'hex') WHERE task_id = $1`, task)
	exec(`UPDATE mail_queue SET tracking_disabled_at = now(), tracking_token = NULL WHERE task_id = $1 AND recipient_email LIKE 'alici09%'`, task)
	expect("eleven of twelve", "lider", strings.Replace(ten, `"tracked_recipients":10`, `"tracked_recipients":11`, 1))
	expect("eleven of twelve", "dk", strings.Replace(ten, `"tracked_recipients":10`, `"tracked_recipients":12`, 1))

	// Past its 90 days no token is left: the retained totals say how many.
	exec(`UPDATE mail_queue SET tracking_disabled_at = now(), tracking_token = NULL WHERE task_id = $1`, task)
	exec(`UPDATE mail_tasks SET tracking_closed_at = now() WHERE id = $1`, task)
	exec(`INSERT INTO mail_task_tracking_totals (task_id, tracked_recipients, unique_opens, unique_likely_human_opens, unique_clickers) VALUES ($1, 10, 7, 7, 1)`, task)
	expect("retained", "lider", ten)
	exec(`UPDATE mail_task_tracking_totals SET tracked_recipients = 9 WHERE task_id = $1`, task)
	expect("nine retained", "lider", `{"sent":12,"skipped":0,"failed":0,"pending":0,"undelivered":1,"returned":1,`+few)
	exec(`DELETE FROM mail_task_tracking_totals WHERE task_id = $1`, task)
	exec(`UPDATE mail_tasks SET tracking_closed_at = NULL WHERE id = $1`, task)
	restore()

	// Nine: withheld from the Leader's seat. An approver, a reader of every
	// send and the sender with skynotify:access read what they did.
	exec(`UPDATE mail_queue SET tracking_token = NULL WHERE task_id = $1 AND recipient_email LIKE 'alici09%'`, task)
	nine := `{"sent":12,"skipped":0,"failed":0,"pending":0,"undelivered":1,"returned":1,"tracking":{"tracked_recipients":9,"opened":7,"clicked":1},"tracking_withheld":false}`
	expect("nine tracked", "lider", `{"sent":12,"skipped":0,"failed":0,"pending":0,"undelivered":1,"returned":1,"tracking":null,"tracking_withheld":true}`)
	for _, who := range []string{"yusuf", "dk", "lider-rollu"} {
		expect("nine tracked", who, nine)
	}

	// Anyone else's request is not found, as an id that is none; a send's id
	// is no request's.
	for name, tc := range map[string]struct {
		who, path string
		status    int
	}{
		"another Team's Leader":      {"diger-lider", path, fiber.StatusNotFound},
		"another Leader of the Team": {"kaptan", path, fiber.StatusNotFound},
		"an unknown request":         {"lider", "/v1/mail_approvals/" + uuid.NewString(), fiber.StatusNotFound},
		"the send's id":              {"lider", "/v1/mail_approvals/" + task.String(), fiber.StatusNotFound},
		"a member":                   {"ayse", path, fiber.StatusForbidden},
	} {
		if status, raw := w.call(tc.who, fiber.MethodGet, tc.path, nil, nil); status != tc.status {
			t.Errorf("%s = %d %s, want %d", name, status, raw, tc.status)
		}
	}

	// No longer the Team's Leader, by core's answer now and not by the one the
	// seat kept: no result. With skynotify:access nothing changes.
	w.leaders.kept = map[string][]teams.Team{lider.sub: {algolab, weblab}}
	w.leaders.led[lider.sub] = []teams.Team{algolab}
	expect("leadership over", "lider", "")
	expect("leadership over", "lider-rollu", nine)
	w.leaders.err = errors.New("core down")
	expect("core down", "lider", "")

	// Leading nothing, they are not let in.
	w.leaders.kept, w.leaders.err, w.leaders.led = nil, nil, map[string][]teams.Team{}
	if status, raw := w.call("lider", fiber.MethodGet, path, nil, nil); status != fiber.StatusForbidden {
		t.Errorf("a Leader of nothing = %d %s", status, raw)
	}
}
