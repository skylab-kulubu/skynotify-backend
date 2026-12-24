package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/recover"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/pkg/validator"
)

// ownIDAnswers are the routes that answered a path id that is no UUID before
// handlers.pathID, each with its own code. Every other route, one added later
// included, answers request.id_invalid.
var ownIDAnswers = map[string]string{
	"GET /v1/form_mail_sources/:id":        "server.not_found",
	"GET /v1/mail_approvals/:id":           "server.not_found",
	"POST /v1/mail_approvals/:id/accept":   "server.not_found",
	"POST /v1/mail_approvals/:id/approve":  "server.not_found",
	"POST /v1/mail_approvals/:id/decline":  "server.not_found",
	"POST /v1/mail_approvals/:id/cancel":   "server.not_found",
	"POST /v1/mail_approvals/:id/withdraw": "server.not_found",
	// These four read the body first; it is missing here.
	"POST /v1/mail_approvals/:id/reject":                 "validation.error",
	"POST /v1/mail_approvals/:id/resubmit":               "validation.error",
	"POST /v1/mail_approvals/:id/return":                 "validation.error",
	"PATCH /v1/mail_approvals/:id/schedule":              "validation.error",
	"POST /v1/me/inbox/:id/archive":                      "server.not_found",
	"POST /v1/me/inbox/:id/read":                         "server.not_found",
	"POST /v1/me/inbox/:id/seen":                         "server.not_found",
	"POST /v1/me/inbox/:id/unread":                       "server.not_found",
	"GET /v1/templates/:id/versions":                     "server.not_found",
	"GET /v1/templates/:id/versions/:versionId":          "server.not_found",
	"POST /v1/templates/:id/versions/:versionId/discard": "server.not_found",
	"POST /v1/templates/:id/versions/:versionId/publish": "server.not_found",
	"POST /v1/templates/:id/versions/:versionId/restore": "server.not_found",
	"POST /v1/templates/:id/drafts":                      "server.not_found",
	"POST /v1/templates/:id/required-variables":          "server.not_found",
	"DELETE /v1/templates/:id/required-variables/:name":  "server.not_found",
	"PUT /v1/templates/:id/variable-labels/:name":        "server.not_found",
	"DELETE /v1/templates/:id/variable-labels/:name":     "server.not_found",
	"GET /v1/mail_queue/:itemId":                         "request.malformed",
	"GET /v1/mail_tasks/:id/content-views":               "request.malformed",
	"GET /v1/mail_tasks/:id/events":                      "request.malformed",
	"GET /v1/mail_tasks/:id/queue/:itemId":               "request.malformed",
	"GET /v1/mail_tasks/:id/tracking":                    "request.malformed",
	"GET /v1/mail_tasks/:id/tracking/recipients":         "request.malformed",
	"DELETE /v1/me/devices/:id":                          "device.invalid",
	"PUT /v1/me/devices/:id":                             "device.invalid",
	"DELETE /v1/suppressions/:id":                        "suppression.id_invalid",
	"POST /v1/suppressions/:id/reactivate":               "suppression.id_invalid",
}

// notUUIDs are the path parameters that are no UUID, with a value each route
// takes.
var notUUIDs = map[string]string{"key": "etkinlik.duyuru", "name": "EventName", "revision": "1"}

// bodiless are the writes that read no body.
var bodiless = map[string]bool{
	"POST /v1/mail_approvals/:id/accept":                 true,
	"POST /v1/mail_approvals/:id/cancel":                 true,
	"POST /v1/mail_approvals/:id/withdraw":               true,
	"POST /v1/mail_tasks/:id/cancel":                     true,
	"POST /v1/mail_tasks/:id/pause":                      true,
	"POST /v1/mail_tasks/:id/resume":                     true,
	"POST /v1/mailing_lists/:id/restore":                 true,
	"POST /v1/me/inbox/:id/archive":                      true,
	"POST /v1/me/inbox/:id/read":                         true,
	"POST /v1/me/inbox/:id/seen":                         true,
	"POST /v1/me/inbox/:id/unread":                       true,
	"POST /v1/me/inbox/read-all":                         true,
	"POST /v1/me/inbox/seen-all":                         true,
	"POST /v1/news_sends/:id/resend-missing":             true,
	"POST /v1/templates/:id/restore":                     true,
	"POST /v1/templates/:id/versions/:versionId/discard": true,
	"POST /v1/templates/:id/versions/:versionId/restore": true,
}

// ownBodyAnswers are the routes that say it with a code of their own.
var ownBodyAnswers = map[string]string{
	"PUT /v1/me/devices/:id":               "device.invalid",
	"POST /v1/suppressions/:id/reactivate": "suppression.reason_required",
}

// countingMailer is a mailer that can count a send's skips, which the route
// asks for before it reads the body.
type countingMailer struct{ mailer.Mailer }

func (countingMailer) CountSkips(context.Context, mailer.SkipCountParams) (mailer.SkipCount, error) {
	return mailer.SkipCount{}, nil
}

type handledRoute struct {
	name, method, path string
	params             []string
}

// handledRoutes is every route of the API reference's route table (allRoutes)
// that takes an operator's or a person's call, and an app that serves each
// with its own handler, under production's Fiber settings, as a caller with
// every role. The handlers have no database: one that gets as far as asking
// it answers 500. The two service endpoints check a service's token first and
// have their own tests.
func handledRoutes(t *testing.T) (*fiber.App, []handledRoute) {
	t.Helper()
	app := fiber.New(newFiberConfig(validator.NewStructValidator(), nil))
	app.Use(recover.New())
	app.Use(func(c fiber.Ctx) error {
		c.Locals("user_id", "30000000-0000-4000-8000-000000000001")
		c.Locals("roles", []string{
			"skynotify:access", "skynotify:mails:read", "skynotify:mails:write", "skynotify:mails:send",
			"skynotify:lists:read", "skynotify:lists:write", "skynotify:templates:read", "skynotify:templates:write",
			handlers.MailApproverRole, handlers.AuditReadRole, handlers.NotificationsSendRole,
			handlers.SuppressionsManageRole, handlers.UnsubscribesReactivateRole,
		})
		return c.Next()
	})
	// allRoutes leaves these two off, and off they answer before the body.
	on := map[string]any{
		"POST /v1/mail_tasks/skip-count": handlers.NewMailHandler(nil, countingMailer{}, nil).CountSkips,
		"POST /v1/news_sends/approved":   handlers.NewNewsSendHandler(nil, nil, nil, nil, handlers.NewsSendOptions{Enabled: true}).SendApproved,
		"POST /v1/news_sends":            handlers.NewNewsSendHandler(nil, nil, nil, nil, handlers.NewsSendOptions{Enabled: true}).Send,
		"POST /v1/news_sends/scheduled":  handlers.NewNewsSendHandler(nil, nil, nil, nil, handlers.NewsSendOptions{Enabled: true}).Schedule,
	}
	var routes []handledRoute
	seen := map[string]bool{}
	for _, r := range allRoutes(t).GetRoutes(true) {
		path := strings.TrimSuffix(r.Path, "/")
		name := r.Method + " " + path
		service := strings.HasPrefix(path, "/v1/account-erasures") || strings.HasPrefix(path, "/v1/tracking-withdrawals")
		if r.Method == fiber.MethodHead || !strings.HasPrefix(path, "/v1/") || service || seen[name] {
			continue
		}
		seen[name] = true
		handler := on[name]
		if handler == nil {
			handler = r.Handlers[len(r.Handlers)-1]
		}
		app.Add([]string{r.Method}, path, handler)
		routes = append(routes, handledRoute{name: name, method: r.Method, path: path, params: r.Params})
	}
	return app, routes
}

// target is the route's path with every id valid but bad.
func (r handledRoute) target(bad string) string {
	path := r.path
	for _, param := range r.params {
		value, ok := notUUIDs[param]
		switch {
		case ok:
		case param == bad:
			value = "gizli-kimlik"
		default:
			value = "40000000-0000-4000-8000-000000000001"
		}
		path = strings.Replace(path, ":"+param, value, 1)
	}
	return path
}

func ask(t *testing.T, app *fiber.App, method, target, body string) (int, apperrors.Problem, string) {
	t.Helper()
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	request.Header.Set("Idempotency-Key", "bozuk-istek-1")
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := app.Test(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(response.Body)
	var problem apperrors.Problem
	if err := json.Unmarshal(raw, &problem); err != nil {
		t.Fatalf("%s %s = %d %s: %v", method, target, response.StatusCode, raw, err)
	}
	return response.StatusCode, problem, string(raw)
}

// stale names the entries of a list above that no route has any more.
func stale[V any](t *testing.T, list map[string]V, met map[string]bool) {
	t.Helper()
	var gone []string
	for name := range list {
		if !met[name] {
			gone = append(gone, name)
		}
	}
	sort.Strings(gone)
	if len(gone) > 0 {
		t.Errorf("listed but not met:\n%s", strings.Join(gone, "\n"))
	}
}

func TestAnIDThatIsNoUUIDIsTheCallersMistakeOnEveryRoute(t *testing.T) {
	t.Parallel()
	app, routes := handledRoutes(t)
	met, named := map[string]bool{}, 0
	for _, route := range routes {
		for _, param := range route.params {
			if _, ok := notUUIDs[param]; ok {
				continue
			}
			met[route.name] = true
			status, problem, raw := ask(t, app, route.method, route.target(param), "")
			if own, ok := ownIDAnswers[route.name]; ok {
				if status >= 500 || problem.Code != own {
					t.Errorf("%s with a bad %s = %d %s, want %s", route.name, param, status, raw, own)
				}
				continue
			}
			named++
			if status != fiber.StatusBadRequest || problem.Code != "request.id_invalid" || problem.Params["field"] != param {
				t.Errorf("%s with a bad %s = %d %s, want 400 request.id_invalid naming it (handlers.pathID)", route.name, param, status, raw)
			}
		}
	}
	stale(t, ownIDAnswers, met)
	t.Logf("%d routes take an id; %d ids answer request.id_invalid", len(met), named)
}

func TestABodyThatIsNotTheDocumentedShapeIsTheCallersMistakeOnEveryRoute(t *testing.T) {
	t.Parallel()
	app, routes := handledRoutes(t)
	met, asked := map[string]bool{}, 0
	for _, route := range routes {
		if route.method != fiber.MethodPost && route.method != fiber.MethodPut && route.method != fiber.MethodPatch {
			continue
		}
		met[route.name] = true
		if bodiless[route.name] {
			continue
		}
		asked++
		for _, body := range []string{`{"gizli-alan": "gizli`, `["gizli-deger"]`, `"gizli-deger"`} {
			status, problem, raw := ask(t, app, route.method, route.target(""), body)
			want, own := ownBodyAnswers[route.name]
			if !own {
				want = "validation.error"
			}
			if status != fiber.StatusBadRequest || problem.Code != want {
				t.Errorf("%s with %s = %d %s, want 400 %s", route.name, body, status, raw, want)
				continue
			}
			if !own && !strings.Contains(raw, `"params":{"errors":[{"field":"body","code":"invalid"}]}`) {
				t.Errorf("%s with %s says %s, want the field body", route.name, body, raw)
			}
			if strings.Contains(raw, "gizli") {
				t.Errorf("%s: the answer quotes the body: %s", route.name, raw)
			}
		}
	}
	stale(t, bodiless, met)
	stale(t, ownBodyAnswers, met)
	t.Logf("%d routes read a body", asked)
}

// A field of the wrong type is answered like a body that is no JSON, and one
// that is only missing still says so itself.
func TestAFieldOfTheWrongTypeIsNotTheServersFault(t *testing.T) {
	t.Parallel()
	app, _ := handledRoutes(t)
	for _, c := range []struct{ target, body, errors string }{
		{"/v1/mailing_lists", `{"name": 5}`, `[{"field":"body","code":"invalid"}]`},
		{"/v1/mail_tasks", `{"template_id": "gizli", "mail_list_id": 1}`, `[{"field":"body","code":"invalid"}]`},
		{"/v1/mailing_lists", `{}`, `[{"field":"name","code":"required"}]`},
	} {
		status, problem, raw := ask(t, app, fiber.MethodPost, c.target, c.body)
		if status != fiber.StatusBadRequest || problem.Code != "validation.error" || !strings.Contains(raw, `"errors":`+c.errors) || strings.Contains(raw, "gizli") {
			t.Errorf("%s with %s = %d %s, want 400 validation.error %s", c.target, c.body, status, raw, c.errors)
		}
	}
}
