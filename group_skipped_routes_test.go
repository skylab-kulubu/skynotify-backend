package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Nerzal/gocloak/v13"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/teams"
)

// A Keycloak group's disabled, unverified and addressless members get no
// mail, on every path that reads a group's recipients, and are counted by why.

func groupMember(name, email string, enabled, verified *bool) *gocloak.User {
	return &gocloak.User{ID: gocloak.StringP(uuid.NewString()), Username: gocloak.StringP(name), FirstName: gocloak.StringP(name),
		Email: gocloak.StringP(email), Enabled: enabled, EmailVerified: verified}
}

// mixedGroup is one member of each kind. An answer that says neither enabled
// nor emailVerified leaves its person in; a disabled account that is also
// unverified is counted once, as disabled.
func mixedGroup() []*gocloak.User {
	yes, no := gocloak.BoolP(true), gocloak.BoolP(false)
	return []*gocloak.User{
		groupMember("acik", "acik@example.org", yes, yes),
		groupMember("belirsiz", "belirsiz@example.org", nil, nil),
		groupMember("kapali", "kapali@example.org", no, yes),
		groupMember("kapali-dogrulanmamis", "kapali2@example.org", no, no),
		groupMember("dogrulanmamis", "dogrulanmamis@example.org", yes, no),
		groupMember("epostasiz", "", yes, no),
	}
}

var (
	mixedMailed  = []string{"acik@example.org", "belirsiz@example.org"}
	mixedSkipped = handlers.GroupSkipped{Disabled: 2, NoEmail: 1, Unverified: 1}
)

type groupSkippedAnswer struct {
	ID             uuid.UUID              `json:"id"`
	RecipientCount *int64                 `json:"recipient_count"`
	GroupSkipped   *handlers.GroupSkipped `json:"group_skipped"`
}

func (a groupSkippedAnswer) check(t *testing.T, path string, recipients int64) {
	t.Helper()
	if a.GroupSkipped == nil || *a.GroupSkipped != mixedSkipped {
		t.Errorf("%s: group_skipped = %+v, want %+v", path, a.GroupSkipped, mixedSkipped)
	}
	if a.RecipientCount == nil || *a.RecipientCount != recipients {
		t.Errorf("%s: recipient_count = %v, want %d", path, a.RecipientCount, recipients)
	}
}

// queuedTo is the addresses a send has a row for.
func (w *approvalWorld) queuedTo(task uuid.UUID) []string {
	w.t.Helper()
	var to []string
	for address := range w.queuedRows(task) {
		to = append(to, address)
	}
	slices.Sort(to)
	return to
}

func TestAGroupSendLeavesOutDisabledAndUnverifiedMembers(t *testing.T) {
	w := newApprovalWorld(t)
	w.directory.groups[w.group.String()] = mixedGroup()
	send := with(w.listSend(), map[string]any{"mail_list_id": w.group})

	status, count := w.countSkips("yusuf", send)
	if status != fiber.StatusOK || count.Recipients != 2 || count.NotSent != 0 || count.GroupSkipped == nil || *count.GroupSkipped != mixedSkipped {
		t.Errorf("skip-count = %d %+v, want 2 recipients and group_skipped %+v", status, count, mixedSkipped)
	}
	if _, count := w.countSkips("yusuf", w.listSend()); count.GroupSkipped != nil {
		t.Errorf("an internal list's skip-count has group_skipped %+v", count.GroupSkipped)
	}

	var created groupSkippedAnswer
	status, raw := w.call("yusuf", http.MethodPost, "/v1/mail_tasks", send, &created)
	if status != fiber.StatusCreated || created.GroupSkipped == nil || *created.GroupSkipped != mixedSkipped || strings.Contains(string(raw), "@") {
		t.Fatalf("send = %d %s", status, raw)
	}
	if to := w.queuedTo(created.ID); !slices.Equal(to, mixedMailed) {
		t.Errorf("queued to %v, want %v", to, mixedMailed)
	}

	request := w.submit("elif", send)
	var read groupSkippedAnswer
	if status, raw := w.call("fatih", http.MethodGet, "/v1/mail_approvals/"+request.ID.String(), nil, &read); status != fiber.StatusOK {
		t.Fatalf("approval = %d %s", status, raw)
	}
	read.check(t, "approval", 2)
	status, approved, failure := w.act("fatih", request.ID, "approve", nil)
	if status != fiber.StatusOK {
		t.Fatalf("approve = %d %+v", status, failure)
	}
	if to := w.queuedTo(approved.send()); !slices.Equal(to, mixedMailed) {
		t.Errorf("approved send queued to %v, want %v", to, mixedMailed)
	}

	app := fiber.New(fiber.Config{ErrorHandler: errorHandler})
	app.Get("/v1/mailing_lists/:id/recipients", handlers.NewListHandler(w.store, w.directory).GetRecipients)
	response, err := app.Test(httptest.NewRequest(http.MethodGet, "/v1/mailing_lists/"+w.group.String()+"/recipients", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var recipients []struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(response.Body).Decode(&recipients); err != nil {
		t.Fatal(err)
	}
	if len(recipients) != 2 || recipients[0].Email != mixedMailed[0] || recipients[1].Email != mixedMailed[1] || response.Header.Get("X-Total-Count") != "2" {
		t.Errorf("recipients = %+v, total %s, want %v", recipients, response.Header.Get("X-Total-Count"), mixedMailed)
	}
}

// A group with no one a send may go to queues nothing, as an empty one.
func TestAGroupWithNoOneToMailQueuesNothing(t *testing.T) {
	w := newApprovalWorld(t)
	w.directory.groups[w.group.String()] = mixedGroup()[2:]
	send := with(w.listSend(), map[string]any{"mail_list_id": w.group})
	if status, raw := w.call("yusuf", http.MethodPost, "/v1/mail_tasks", send, nil); status != fiber.StatusNotFound {
		t.Errorf("send = %d %s, want 404", status, raw)
	}
	w.nothingWritten()
}

func TestTeamMailLeavesOutDisabledAndUnverifiedMembers(t *testing.T) {
	w := newTeamWorld(t)
	// The Sub-team's members are the Team's too: each is counted once.
	members := mixedGroup()
	w.directory.groups[teamWeblab.String()] = members
	w.directory.groups[teamAlgolab.String()] = members

	_, request, failure := w.submitAs("lider", w.teamSend(teamWeblab, teamAlgolab))
	var read groupSkippedAnswer
	if status, raw := w.call("yusuf", http.MethodGet, "/v1/mail_approvals/"+request.ID.String(), nil, &read); status != fiber.StatusOK {
		t.Fatalf("request = %d %s (%+v)", status, raw, failure)
	}
	read.check(t, "Team mail's approval", 2)

	status, approved, failure := w.act("yusuf", request.ID, "approve", nil)
	if status != fiber.StatusOK {
		t.Fatalf("approve = %d %+v", status, failure)
	}
	var to []string
	for _, task := range approved.TaskIDs {
		to = append(to, w.queuedTo(task)...)
	}
	slices.Sort(to)
	if !slices.Equal(to, mixedMailed) {
		t.Errorf("Team mail queued to %v, want %v", to, mixedMailed)
	}
}

func TestTeamAudiencesCountWhomASendGoesTo(t *testing.T) {
	directory := &approverDirectory{groups: map[string][]*gocloak.User{chainTeam.String(): mixedGroup()}}
	leaders := &chainLeaders{led: map[string][]teams.Team{lider.sub: {{ID: chainTeam, Path: "/UYELER/ARGE/WEBLAB"}}}}
	app := fiber.New(fiber.Config{ErrorHandler: errorHandler})
	app.Get("/v1/me/team_audiences", func(c fiber.Ctx) error {
		c.Locals("user_id", lider.sub)
		return handlers.NewTeamMailHandler(leaders, directory).Audiences(c)
	})
	response, err := app.Test(httptest.NewRequest(http.MethodGet, "/v1/me/team_audiences", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var got struct {
		Teams []groupSkippedAnswer `json:"teams"`
	}
	if err := json.NewDecoder(response.Body).Decode(&got); err != nil || response.StatusCode != fiber.StatusOK || len(got.Teams) != 1 {
		t.Fatalf("team_audiences = %d %+v (%v)", response.StatusCode, got, err)
	}
	got.Teams[0].check(t, "team_audiences", 2)
}

// A scheduled send reads the group when it goes out, by the same rule.
func TestAScheduledGroupSendLeavesOutDisabledAndUnverifiedMembers(t *testing.T) {
	w := newScheduleWorld(t)
	w.directory.groups[w.group.String()] = mixedGroup()
	task := w.scheduleList(map[string]any{"mail_list_id": w.group})
	w.elapse(task, 12*time.Minute)
	if fired := w.fire(w.first); fired != 1 {
		t.Fatalf("%d sends fired, want 1", fired)
	}
	if to := w.queuedTo(task); !slices.Equal(to, mixedMailed) {
		t.Errorf("scheduled send queued to %v, want %v", to, mixedMailed)
	}

	w.directory.groups[w.group.String()] = mixedGroup()[2:]
	task = w.scheduleList(map[string]any{"mail_list_id": w.group})
	w.elapse(task, 12*time.Minute)
	w.fire(w.first)
	if got := w.read(task).error(); got != "audience_empty" {
		t.Errorf("a group with no one to mail: error %q, want audience_empty", got)
	}
}
