package main

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/docs"
	"github.com/skylab-kulubu/skynotify-backend/internal/accessgate"
)

// GET /v1/me/access through the route table production registers: what each
// kind of person is told they may do, held against what the routes then let
// them do.

// boardRoles and adminRoles are what Keycloak maps to YK and ADMIN
// (e-skylab-keycloak config/reconcile-account-center.sh
// SKYNOTIFY_PRIVILEGED_ROLE_DEFINITIONS): the same but for deciding requests.
var (
	adminRoles = []string{"skynotify:access", "skynotify:templates:read", "skynotify:lists:read", "skynotify:mails:read",
		"skynotify:mails:write", "skynotify:mails:send", "skynotify:system-mails:read", "skynotify:suppressions:manage",
		"skynotify:unsubscribes:reactivate"}
	boardRoles  = append(slices.Clone(adminRoles), "skynotify:mails:approve")
	leaderRoles = []string{"skynotify:access", "skynotify:templates:read"}
)

func withRole(roles []string, more ...string) []string { return append(slices.Clone(roles), more...) }

// What each person may do; anything not named is false.
var accessProfiles = map[string]struct {
	sub   uuid.UUID
	roles []string
	entry string
	can   []string
}{
	"board": {chainStaff, boardRoles, "roles", []string{
		"template.read", "list.read", "send.read", "send.to_list", "send.to_people", "send.draft", "send.control_own", "send.control_any",
		"send.retry_own", "send.retry_any", "send.retry_uncertain", "news.prepare", "news.send", "approval.read_own",
		"approval.read_any", "approval.submit", "approval.submit_to_list", "approval.decide", "suppression.read",
		"suppression.read_bounces", "suppression.read_reactivations", "suppression.remove", "suppression.reactivate"}},
	"admin": {chainStaff, adminRoles, "roles", []string{
		"template.read", "list.read", "send.read", "send.to_list", "send.to_people", "send.draft", "send.control_own", "send.control_any",
		"send.retry_own", "send.retry_any", "news.prepare", "news.send", "approval.read_own", "approval.read_any",
		"approval.submit", "approval.submit_to_list", "suppression.read", "suppression.read_bounces",
		"suppression.read_reactivations", "suppression.remove", "suppression.reactivate"}},
	// Reads everything, writes nothing.
	"dk": {chainStaff, dkRoles, "roles", []string{
		"template.read", "list.read", "send.read", "send.read_content_views", "csv_download.read", "test_mail.read", "approval.read_own",
		"approval.read_any", "suppression.read", "suppression.read_bounces", "suppression.read_reactivations"}},
	"leader":             {chainCaptain, leaderRoles, "roles", []string{"template.read", "send.draft", "approval.read_own", "approval.submit"}},
	"team seat, no role": {chainLeader, nil, "team_seat", []string{"approval.read_own"}},
	// Without skynotify:access another role is worth nothing.
	"team seat, an approver's role": {chainLeader, []string{"skynotify:mails:approve", "skynotify:mails:read"}, "team_seat", []string{"approval.read_own"}},
	"template author": {chainStaff, withRole(leaderRoles, "skynotify:templates:write"), "roles", []string{
		"template.read", "template.write", "send.draft", "approval.read_own", "approval.submit"}},
	"list author": {chainStaff, withRole(leaderRoles, "skynotify:lists:read", "skynotify:lists:write"), "roles", []string{
		"template.read", "list.read", "list.write", "send.draft", "approval.read_own", "approval.submit", "approval.submit_to_list"}},
	"approver": {chainStaff, []string{"skynotify:access", "skynotify:mails:approve"}, "roles", []string{
		"send.retry_own", "send.retry_any", "send.retry_uncertain", "approval.read_own", "approval.read_any", "approval.decide"}},
	// mails:write alone: their own sends only, no News send.
	"sender": {chainStaff, []string{"skynotify:access", "skynotify:mails:write"}, "roles", []string{
		"send.to_list", "send.to_people", "send.draft", "send.control_own", "send.retry_own", "news.prepare", "approval.read_own"}},
	"sender to people": {chainStaff, withRole(leaderRoles, "skynotify:mails:send"), "roles", []string{
		"template.read", "send.to_people", "send.draft", "approval.read_own", "approval.submit"}},
	"access only":               {chainMember, []string{"skynotify:access"}, "roles", []string{"approval.read_own"}},
	"nobody":                    {chainMember, nil, "none", nil},
	"nobody, a role, no access": {chainMember, []string{"skynotify:mails:write", "skynotify:mails:send"}, "none", nil},
}

// accessRoutes is one route per value of `can` that a guard decides before
// anything is read: the value and a 403 there must be opposites.
var accessRoutes = map[string][3]string{
	"template.read":           {fiber.MethodGet, "/v1/templates"},
	"template.write":          {fiber.MethodPost, "/v1/templates", "{}"},
	"list.read":               {fiber.MethodGet, "/v1/mailing_lists"},
	"list.write":              {fiber.MethodPost, "/v1/mailing_lists", "{}"},
	"send.read":               {fiber.MethodGet, "/v1/mail_tasks"},
	"send.read_content_views": {fiber.MethodGet, "/v1/mail_tasks/:id/content-views"},
	"csv_download.read":       {fiber.MethodGet, "/v1/csv_downloads"},
	"test_mail.read":          {fiber.MethodGet, "/v1/mail_test_sends"},
	"send.to_list":            {fiber.MethodPost, "/v1/mail_tasks", "{}"},
	"send.to_people":          {fiber.MethodPost, "/v1/mail_tasks/single", "{}"},
	"send.draft":              {fiber.MethodPut, "/v1/mail_task_drafts/:id", "{}"},
	"send.control_own":        {fiber.MethodPost, "/v1/mail_tasks/:id/pause"},
	"send.retry_own":          {fiber.MethodPost, "/v1/mail_tasks/:id/retry-failed"},
	"news.prepare":            {fiber.MethodPost, "/v1/news_sends/preview", "{}"},
	"news.send":               {fiber.MethodPost, "/v1/news_sends", "{}"},
	"approval.read_own":       {fiber.MethodGet, "/v1/mail_approvals"},
	"approval.submit":         {fiber.MethodPost, "/v1/mail_approvals", "{}"},
	"approval.submit_to_list": {fiber.MethodPost, "/v1/mail_approvals",
		`{"template_id":"` + uuid.NewString() + `","mail_list_id":"` + uuid.NewString() + `"}`},
	"approval.decide":                {fiber.MethodPost, "/v1/mail_approvals/:id/approve", "{}"},
	"suppression.read":               {fiber.MethodGet, "/v1/suppressions"},
	"suppression.read_bounces":       {fiber.MethodGet, "/v1/suppressions/bounces"},
	"suppression.read_reactivations": {fiber.MethodGet, "/v1/suppressions/reactivations"},
	"suppression.remove":             {fiber.MethodDelete, "/v1/suppressions/:id"},
	"suppression.reactivate":         {fiber.MethodPost, "/v1/suppressions/:id/reactivate"},
}

// accessByRecord is one route per value a handler decides on the record it
// read; TestAccessAgreesOnARecord asks them about another person's (:send, a
// send to a list; :request, a request for approval).
var accessByRecord = map[string][3]string{
	"send.control_any":     {fiber.MethodPost, "/v1/mail_tasks/:send/pause"},
	"send.retry_any":       {fiber.MethodPost, "/v1/mail_tasks/:send/retry-failed"},
	"send.retry_uncertain": {fiber.MethodPost, "/v1/mail_tasks/:send/retry-failed", `{"include_uncertain":true}`},
	"approval.read_any":    {fiber.MethodGet, "/v1/mail_approvals/:request"},
}

type accessAnswer struct {
	Entry    string          `json:"entry"`
	Can      map[string]bool `json:"can"`
	TeamSeat *struct {
		Teams []struct {
			ID          uuid.UUID         `json:"id"`
			Path        string            `json:"path"`
			Code        string            `json:"code"`
			DisplayName map[string]string `json:"display_name"`
		} `json:"teams"`
	} `json:"team_seat"`
}

func (w *chainWorld) person(who string, sub uuid.UUID, roles []string) {
	w.t.Helper()
	w.tokens[who] = chainToken(w.t, jwt.MapClaims{"sub": sub.String(), "azp": "admin", "aud": []string{"skynotify"}, "test_roles": roles})
}

func (w *chainWorld) access(who string) accessAnswer {
	w.t.Helper()
	status, raw := w.call(who, fiber.MethodGet, "/v1/me/access", "")
	var got accessAnswer
	if status != fiber.StatusOK || json.Unmarshal(raw, &got) != nil {
		w.t.Fatalf("%s: access = %d %s", who, status, raw)
	}
	return got
}

func TestAccessSaysWhatEachPersonMayDo(t *testing.T) {
	w := newChainWorld(t, true, nil)
	for who, profile := range accessProfiles {
		t.Run(who, func(t *testing.T) {
			w.person(who, profile.sub, profile.roles)
			got := w.access(who)
			var can []string
			for key, value := range got.Can {
				if value {
					can = append(can, key)
				}
			}
			slices.Sort(can)
			want := slices.Sorted(slices.Values(profile.can))
			if got.Entry != profile.entry || !slices.Equal(can, want) {
				t.Errorf("entry %q, can %v\nwant %q, %v", got.Entry, can, profile.entry, want)
			}
			if (got.TeamSeat != nil) != (profile.entry == "team_seat") {
				t.Errorf("team_seat = %+v with entry %q", got.TeamSeat, got.Entry)
			}
		})
	}
}

// For every person, a value decided before a record is read is true exactly
// when the route it stands for does not refuse them.
func TestAccessAgreesWithTheRoutes(t *testing.T) {
	w := newChainWorld(t, true, nil)
	for who, profile := range accessProfiles {
		t.Run(who, func(t *testing.T) {
			w.person(who, profile.sub, profile.roles)
			got := w.access(who)
			for key, route := range accessRoutes {
				status, raw := w.call(who, route[0], concrete(route[1]), route[2])
				if allowed := status != fiber.StatusForbidden; allowed != got.Can[key] {
					t.Errorf("%s = %v, but %s %s = %d %s", key, got.Can[key], route[0], route[1], status, raw)
				}
			}
			keys := slices.Sorted(maps.Keys(got.Can))
			known := slices.Sorted(slices.Values(slices.AppendSeq(slices.Collect(maps.Keys(accessRoutes)), maps.Keys(accessByRecord))))
			if !slices.Equal(keys, known) {
				t.Errorf("can has %v\nthe test knows %v", keys, known)
			}
		})
	}
}

// The values decided on a record, on another person's: true, and the route lets
// them (409 once past the permission check: the send has no failure to retry);
// false, and it refuses them (404 for a request they may not know of).
func TestAccessAgreesOnARecord(t *testing.T) {
	records := newApprovalWorld(t)
	request := records.submit("elif", records.listSend())
	approved := records.submit("elif", records.listSend())
	status, answer, failure := records.act("fatih", approved.ID, "approve", nil)
	if status != fiber.StatusOK || answer.send() == uuid.Nil {
		t.Fatalf("approve = %d %+v", status, failure)
	}
	ids := strings.NewReplacer(":send", answer.send().String(), ":request", request.ID.String())

	w := newChainWorldOn(t, true, nil, records.store)
	for who, profile := range accessProfiles {
		t.Run(who, func(t *testing.T) {
			w.person(who, profile.sub, profile.roles)
			got := w.access(who)
			for key, route := range accessByRecord {
				status, raw := w.call(who, route[0], ids.Replace(route[1]), route[2])
				refused := status == fiber.StatusForbidden || (key == "approval.read_any" && status == fiber.StatusNotFound)
				let := status == fiber.StatusOK || status == fiber.StatusConflict
				if got.Can[key] && !let || !got.Can[key] && !refused {
					t.Errorf("%s = %v, but %s %s = %d %s", key, got.Can[key], route[0], route[1], status, raw)
				}
			}
		})
	}
}

// The API document says every value is always there, so a generated client's
// type has none optional; team_seat is there too, and may be null.
func TestAccessIsRequiredInTheAPIDocument(t *testing.T) {
	var document struct {
		Components struct {
			Schemas map[string]struct {
				Required   []string                   `json:"required"`
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(docs.OpenAPI, &document); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"handlers.Access", "handlers.AccessCan", "handlers.AccessTeamSeat", "handlers.AccessTeam"} {
		schema := document.Components.Schemas[name]
		slices.Sort(schema.Required)
		if properties := slices.Sorted(maps.Keys(schema.Properties)); len(properties) == 0 || !slices.Equal(schema.Required, properties) {
			t.Errorf("%s requires %v of %v", name, schema.Required, properties)
		}
	}
	if seat := string(document.Components.Schemas["handlers.Access"].Properties["team_seat"]); !strings.Contains(seat, `"null"`) {
		t.Errorf("team_seat may not be null: %s", seat)
	}
}

// A Leader's seat names their Teams, and the answer no address.
func TestAccessNamesTheTeamsOfTheSeat(t *testing.T) {
	w := newChainWorld(t, true, nil)
	got := w.access("leader")
	if got.TeamSeat == nil || len(got.TeamSeat.Teams) != 1 {
		t.Fatalf("team_seat = %+v", got.TeamSeat)
	}
	if team := got.TeamSeat.Teams[0]; team.ID != chainTeam || team.Path != "/UYELER/ARGE/WEBLAB/FRONTEND" || team.Code != "FRONTEND" || team.DisplayName["tr"] != "Ön Yüz" {
		t.Fatalf("team = %+v", team)
	}
	if _, raw := w.call("leader", fiber.MethodGet, "/v1/me/access", ""); strings.Contains(string(raw), "@") {
		t.Fatalf("an address in the answer: %s", raw)
	}
}

// While core does not say who leads a Team, a caller without skynotify:access
// is told so (503, as on Team mail's routes), never that they have no seat;
// one with it is answered without core.
func TestAccessSaysWhenTheSeatCannotBeRead(t *testing.T) {
	w := newChainWorld(t, true, nil)
	w.leaders.err = errors.New("core down")
	for _, who := range []string{"leader", "member"} {
		request := httptest.NewRequest(fiber.MethodGet, "/v1/me/access", nil)
		request.Header.Set("Authorization", "Bearer "+w.tokens[who])
		response, err := w.app.Test(request, fiber.TestConfig{Timeout: 10 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(response.Body)
		if response.StatusCode != fiber.StatusServiceUnavailable || response.Header.Get("Retry-After") == "" ||
			response.Header.Get("Cache-Control") != "no-store" || !strings.Contains(string(raw), "team_mail.leadership_unavailable") {
			t.Fatalf("%s: %d %v %s", who, response.StatusCode, response.Header, raw)
		}
	}
	calls := w.leaders.calls
	if got := w.access("staff"); got.Entry != "roles" || !got.Can["send.read"] || w.leaders.calls != calls {
		t.Fatalf("with skynotify:access = %+v, core asked %d times", got, w.leaders.calls-calls)
	}
}

// With Team mail off there is no seat, and core is not asked.
func TestAccessWithTeamMailOff(t *testing.T) {
	w := newChainWorld(t, false, nil)
	if got := w.access("leader"); got.Entry != "none" || got.TeamSeat != nil || got.Can["approval.read_own"] {
		t.Fatalf("a Leader = %+v", got)
	}
	if got := w.access("staff"); got.Entry != "roles" || !got.Can["approval.read_own"] {
		t.Fatalf("staff = %+v", got)
	}
}

// Only a person's own token issued for SkyNotify, only about themselves, kept
// by no cache, behind the account access gate.
func TestAccessIsThePersonsOwn(t *testing.T) {
	w := newChainWorld(t, true, nil)
	w.tokens["service-with-roles"] = chainToken(t, jwt.MapClaims{"sub": chainService.String(), "azp": "core", "client_id": "core",
		"aud": []string{"skynotify"}, "test_roles": boardRoles})
	for who, want := range map[string]struct {
		status int
		code   string
	}{
		"service":            {fiber.StatusForbidden, "auth.person_required"},
		"service-with-roles": {fiber.StatusForbidden, "auth.person_required"},
		"leader-other-aud":   {fiber.StatusUnauthorized, "server.unauthorized"},
		"":                   {fiber.StatusUnauthorized, "server.unauthorized"},
	} {
		status, raw := w.call(who, fiber.MethodGet, "/v1/me/access", "")
		var problem struct {
			Code   string `json:"code"`
			Status int    `json:"status"`
		}
		if json.Unmarshal(raw, &problem) != nil || status != want.status || problem.Code != want.code || problem.Status != want.status {
			t.Errorf("%q = %d %s, want %d %s", who, status, raw, want.status, want.code)
		}
	}

	// Another person named in the address changes nothing.
	status, raw := w.call("member", fiber.MethodGet, "/v1/me/access?sub="+chainStaff.String()+"&user_id="+chainStaff.String(), "")
	if status != fiber.StatusOK || !strings.Contains(string(raw), `"entry":"none"`) {
		t.Errorf("asked about someone else = %d %s", status, raw)
	}

	request := httptest.NewRequest(fiber.MethodGet, "/v1/me/access", nil)
	request.Header.Set("Authorization", "Bearer "+w.tokens["staff"])
	response, err := w.app.Test(request, fiber.TestConfig{Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if got := response.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}

	gated := newChainWorld(t, true, &routeTestGate{decision: accessgate.Blocked})
	if status, raw := gated.call("staff", fiber.MethodGet, "/v1/me/access", ""); status != fiber.StatusUnauthorized && status != fiber.StatusForbidden {
		t.Errorf("a blocked account = %d %s", status, raw)
	}
	if status, raw := gated.call("leader", fiber.MethodGet, "/v1/me/access", ""); status != fiber.StatusUnauthorized && status != fiber.StatusForbidden {
		t.Errorf("a blocked Leader = %d %s", status, raw)
	}
	if gated.leaders.calls != 0 {
		t.Error("core was asked about a blocked account")
	}
}
