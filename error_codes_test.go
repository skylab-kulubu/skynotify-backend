package main

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/pkg/validator"
)

// refusal asks app and decodes the problem it answers.
func refusal(t *testing.T, app *fiber.App, method, target string) (int, apperrors.Problem, string) {
	t.Helper()
	response, raw := call(t, app, method, target)
	var problem apperrors.Problem
	if err := json.Unmarshal([]byte(raw), &problem); err != nil {
		t.Fatalf("%s %s = %d, body %s: %v", method, target, response.StatusCode, raw, err)
	}
	return response.StatusCode, problem, raw
}

// A query or id a route does not take is refused before the database is
// asked, so these routes run without one.
func TestARequestSaysWhatIsWrongWithIt(t *testing.T) {
	t.Parallel()
	app := fiber.New(fiber.Config{ErrorHandler: errorHandler})
	api := app.Group("/v1")
	api.Use(func(c fiber.Ctx) error {
		c.Locals("user_id", suppressionOperator)
		c.Locals("roles", []string{"skynotify:access", "skynotify:mails:read", handlers.SuppressionsManageRole, handlers.UnsubscribesReactivateRole})
		return c.Next()
	})
	auth := middlewares.NewAuthMiddleware("skynotify", "http://keycloak.invalid/realms/skylab", middlewares.AudienceOff)
	registerSuppressionRoutes(api, auth, handlers.NewSuppressionHandler(nil))
	registerMailTaskRoutes(api, auth, handlers.NewMailHandler(nil, idleMailer{}, noGroups{}))

	const send = "/v1/mail_tasks/40000000-0000-4000-8000-000000000001"
	for _, c := range []struct{ method, target, code string }{
		{fiber.MethodGet, "/v1/suppressions?q=" + strings.Repeat("a", 255), "suppression.query_too_long"},
		{fiber.MethodGet, "/v1/suppressions?reason=spam", "suppression.reason_invalid"},
		{fiber.MethodDelete, "/v1/suppressions/ayse@example.com", "suppression.id_invalid"},
		{fiber.MethodPost, "/v1/suppressions/ayse@example.com/reactivate", "suppression.id_invalid"},
		{fiber.MethodGet, "/v1/suppressions/bounces?days=0", "suppression.days_invalid"},
		{fiber.MethodGet, "/v1/suppressions/bounces?days=91", "suppression.days_invalid"},
		{fiber.MethodGet, "/v1/suppressions/bounces?days=x", "suppression.days_invalid"},
		{fiber.MethodGet, "/v1/suppressions/soft-bounces?q=" + strings.Repeat("a", 255), "suppression.query_too_long"},
		{fiber.MethodGet, send + "/queue/x", "request.malformed"},
		{fiber.MethodGet, "/v1/mail_tasks/x/events", "request.malformed"},
		{fiber.MethodGet, "/v1/mail_tasks/x/tracking", "request.malformed"},
	} {
		status, problem, raw := refusal(t, app, c.method, c.target)
		if status != fiber.StatusBadRequest || problem.Status != status || problem.Code != c.code {
			t.Errorf("%s %.60s = %d %s, want 400 %s", c.method, c.target, status, raw, c.code)
		}
	}
}

// What Fiber refuses itself keeps its status and params and says which part
// of the request it was; a status without a code of its own stays unknown.
func TestFibersOwnRefusalsHaveCodes(t *testing.T) {
	t.Parallel()
	app := fiber.New(fiber.Config{ErrorHandler: errorHandler})
	app.Get("/:status", func(c fiber.Ctx) error { return fiber.NewError(fiber.Params[int](c, "status")) })
	for path, code := range map[string]string{
		"/400": "request.malformed",
		"/413": "request.too_large",
		"/431": "request.headers_too_large",
		"/404": "server.not_found",
		"/405": "server.method_not_allowed",
		"/422": "validation.error",
		"/429": "server.too_many_requests",
		"/408": "server.unknown_error",
		"/501": "server.unknown_error",
	} {
		status, problem, raw := refusal(t, app, fiber.MethodGet, path)
		wantStatus := path[1:]
		if path == "/422" { // Answered as every other validation.error.
			wantStatus = "400"
		}
		if got := problem.Params["original_code"]; problem.Code != code || wantStatus != strconv.Itoa(status) || got == nil || strconv.Itoa(int(got.(float64))) != path[1:] {
			t.Errorf("%s = %d %s, want %s %s with the original code", path, status, raw, wantStatus, code)
		}
	}
}

// The refusals the server makes before any route runs, under production's
// Fiber settings.
func TestTheServersSizeLimitsHaveCodes(t *testing.T) {
	t.Parallel()
	config := newFiberConfig(validator.NewStructValidator(), nil)
	config.BodyLimit = 1 << 10
	app := fiber.New(config)
	app.Post("/", func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusNoContent) })
	// app.Test returns the server's read error in place of its answer, so
	// the requests go over a connection.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = app.Listener(listener, fiber.ListenConfig{DisableStartupMessage: true}) }()
	t.Cleanup(func() { _ = app.Shutdown() })

	for _, c := range []struct {
		name         string
		body, header int
		status       int
		code         string
	}{
		{"body", 2 << 10, 1, fiber.StatusRequestEntityTooLarge, "request.too_large"},
		{"headers", 1, 20 << 10, fiber.StatusRequestHeaderFieldsTooLarge, "request.headers_too_large"},
	} {
		request, err := http.NewRequest(fiber.MethodPost, "http://"+listener.Addr().String()+"/", strings.NewReader(strings.Repeat("a", c.body)))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("X-Long", strings.Repeat("a", c.header))
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		raw, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		var problem apperrors.Problem
		if err := json.Unmarshal(raw, &problem); err != nil {
			t.Fatalf("%s: %d %s: %v", c.name, response.StatusCode, raw, err)
		}
		if response.StatusCode != c.status || problem.Code != c.code {
			t.Errorf("%s = %d %s, want %d %s", c.name, response.StatusCode, raw, c.status, c.code)
		}
	}
}

// A constraint with no code of its own answers server.conflict; no answer
// tells the constraint, the table or the value that clashed.
func TestAUniqueConflictHasACodeOnlyWhereItIsKnown(t *testing.T) {
	t.Parallel()
	for constraint, code := range map[string]string{
		"templates_key_key":              "template.key_taken",
		"recipients_email_key":           "server.conflict",
		"template_versions_template_seq": "server.conflict",
		"":                               "server.conflict",
	} {
		app := fiber.New(fiber.Config{ErrorHandler: errorHandler})
		app.Post("/", func(fiber.Ctx) error {
			return &pgconn.PgError{
				Code: "23505", ConstraintName: constraint, TableName: "sql_table",
				Message: "duplicate key value violates unique constraint", Detail: "Key (email)=(ayse@example.com) already exists.",
			}
		})
		status, problem, raw := refusal(t, app, fiber.MethodPost, "/")
		if status != fiber.StatusConflict || problem.Code != code || problem.Params != nil {
			t.Errorf("%q = %d %s, want 409 %s without params", constraint, status, raw, code)
		}
		for _, secret := range []string{"sql_table", "duplicate key", "ayse@example.com", constraint} {
			if secret != "" && strings.Contains(raw, secret) {
				t.Errorf("%q: the answer tells %q: %s", constraint, secret, raw)
			}
		}
	}
}
