package main

import (
	"context"
	"net/http"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/internal/migrations"
	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

// dkRoles are the skynotify roles Keycloak maps to DK (e-skylab-keycloak
// config/reconcile-account-center.sh SKYNOTIFY_PRIVILEGED_ROLE_DEFINITIONS):
// none of templates:read, lists:read or a suppression role.
var dkRoles = []string{"skynotify:access", "skynotify:mails:read", "skynotify:system-mails:read", "skynotify:audit:read"}

// DK reads everything and writes nothing (e-skylab ADR-0077; Yusuf
// 2026-12-05): with skynotify:mails:read it reads the templates, their
// versions and the content switch's history, and every template write
// refuses it.
func TestDKReadsTemplatesAndWritesNone(t *testing.T) {
	app, template := templateRoutesApp(t, dkRoles...)
	id := "/v1/templates/" + template.ID.String()
	for _, path := range []string{"/v1/templates", id, id + "/versions", id + "/content-sensitive/events"} {
		if status, body := sendJSON(t, app, fiber.MethodGet, path, nil); status != fiber.StatusOK {
			t.Errorf("DK GET %s = %d %s, want 200", path, status, body)
		}
	}
	for _, write := range []struct {
		method, path string
		body         any
	}{
		{fiber.MethodPost, "/v1/templates", map[string]any{"name": "Yeni", "subject": "x", "html_content": "<p>x</p>", "plain_text_content": "x", "react_email_content": ""}},
		{fiber.MethodDelete, id, nil},
		{fiber.MethodPost, id + "/restore", nil},
		{fiber.MethodPost, id + "/drafts", map[string]any{"subject": "x"}},
		{fiber.MethodPut, id + "/content-sensitive", map[string]any{"content_sensitive": true}},
		{fiber.MethodPut, id + "/variable-labels/FullName", map[string]any{"label": "Ad"}},
	} {
		if status, body := sendJSON(t, app, write.method, write.path, write.body); status != fiber.StatusForbidden {
			t.Errorf("DK %s %s = %d %s, want 403", write.method, write.path, status, body)
		}
	}
}

// DK reads the mailing lists and their recipients, and changes none.
func TestDKReadsListsAndWritesNone(t *testing.T) {
	postgres := testpostgres.StartDatabase(t)
	ctx := context.Background()
	if _, err := migrations.Run(ctx, postgres.URL, 0); err != nil {
		t.Fatal(err)
	}
	store := database.NewStore(postgres.Pool)
	list, err := store.CreateMailingList(ctx, "WebLab")
	if err != nil {
		t.Fatal(err)
	}
	app := fiber.New(fiber.Config{ErrorHandler: errorHandler})
	api := app.Group("/v1")
	api.Use(func(c fiber.Ctx) error {
		c.Locals("user_id", "31ef736f-72da-4a40-8791-d523199cf9f0")
		c.Locals("roles", dkRoles)
		return c.Next()
	})
	auth := middlewares.NewAuthMiddleware("skynotify", "http://keycloak.invalid/realms/skylab", middlewares.AudienceOff)
	registerListRoutes(api, auth, handlers.NewListHandler(store, noGroups{}))

	id := "/v1/mailing_lists/" + list.ID.String()
	for _, path := range []string{"/v1/mailing_lists", id, id + "/recipients"} {
		if status, body := sendJSON(t, app, fiber.MethodGet, path, nil); status != fiber.StatusOK {
			t.Errorf("DK GET %s = %d %s, want 200", path, status, body)
		}
	}
	for _, write := range [][2]string{
		{fiber.MethodPost, "/v1/mailing_lists"},
		{fiber.MethodPatch, id},
		{fiber.MethodDelete, id},
		{fiber.MethodPost, id + "/restore"},
		{fiber.MethodPost, id + "/recipients"},
	} {
		if status, body := sendJSON(t, app, write[0], write[1], map[string]any{"name": "x", "full_name": "x", "email": "x@example.com"}); status != fiber.StatusForbidden {
			t.Errorf("DK %s %s = %d %s, want 403", write[0], write[1], status, body)
		}
	}
}

// DK reads the suppression list, the bounce rate, the repeated soft bounces
// and the reversals, and neither removes a bounce nor reverses an unsubscribe.
func TestDKReadsTheSuppressionListAndChangesNothing(t *testing.T) {
	app, _ := suppressionApp(t, dkRoles...)
	for _, path := range []string{"/v1/suppressions", "/v1/suppressions/bounces", "/v1/suppressions/soft-bounces", "/v1/suppressions/reactivations"} {
		if response, body := call(t, app, http.MethodGet, path); response.StatusCode != http.StatusOK {
			t.Errorf("DK GET %s = %d %s, want 200", path, response.StatusCode, body)
		}
	}
	for _, write := range [][2]string{
		{http.MethodDelete, "/v1/suppressions/60000000-0000-4000-8000-000000000001"},
		{http.MethodPost, "/v1/suppressions/60000000-0000-4000-8000-000000000001/reactivate"},
	} {
		if response, body := call(t, app, write[0], write[1]); response.StatusCode != http.StatusForbidden {
			t.Errorf("DK %s %s = %d %s, want 403", write[0], write[1], response.StatusCode, body)
		}
	}
}
