package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/migrations"
	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

// A page on another origin reads a list's total: the browser hides every
// header the answer does not name in Access-Control-Expose-Headers. Refusals
// name them too (Retry-After), once.
func TestAListsTotalIsReadableFromThePanel(t *testing.T) {
	postgres := testpostgres.StartDatabase(t)
	if _, err := migrations.Run(context.Background(), postgres.URL, 0); err != nil {
		t.Fatal(err)
	}
	w := newChainWorldOn(t, false, nil, database.NewStore(postgres.Pool))

	for _, tc := range []struct {
		who, path string
		want      int
	}{
		{"staff", "/v1/mail_tasks", fiber.StatusOK},
		{"member", "/v1/mail_tasks", fiber.StatusForbidden},
		{"", "/v1/mail_tasks", fiber.StatusUnauthorized},
		{"", "/v1/me/inbox", fiber.StatusUnauthorized},
	} {
		request := httptest.NewRequest(fiber.MethodGet, tc.path, nil)
		request.Header.Set(fiber.HeaderOrigin, "https://panel.example.org")
		if tc.who != "" {
			request.Header.Set(fiber.HeaderAuthorization, "Bearer "+w.tokens[tc.who])
		}
		response, err := w.app.Test(request, fiber.TestConfig{Timeout: 10 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != tc.want {
			t.Fatalf("GET %s as %q = %d, want %d", tc.path, tc.who, response.StatusCode, tc.want)
		}
		if tc.want == fiber.StatusOK && response.Header.Get("X-Total-Count") == "" {
			t.Errorf("GET %s has no X-Total-Count", tc.path)
		}
		values := response.Header.Values(fiber.HeaderAccessControlExposeHeaders)
		if len(values) != 1 {
			t.Fatalf("GET %s as %q: Access-Control-Expose-Headers = %q, want it once", tc.path, tc.who, values)
		}
		for _, header := range []string{"X-Total-Count", "Content-Disposition", "Retry-After"} {
			if !slices.Contains(strings.Split(values[0], ", "), header) {
				t.Errorf("GET %s as %q exposes %q, not %s", tc.path, tc.who, values[0], header)
			}
		}
	}
}

// What no page reads names nothing: the health check and the metrics.
func TestTheHealthCheckAndTheMetricsExposeNoHeader(t *testing.T) {
	app := allRoutes(t)
	for _, path := range []string{"/health", "/v1/metrics"} {
		response, err := app.Test(httptest.NewRequest(http.MethodGet, path, nil))
		if err != nil {
			t.Fatal(err)
		}
		if got := response.Header.Values(fiber.HeaderAccessControlExposeHeaders); len(got) != 0 {
			t.Errorf("GET %s: Access-Control-Expose-Headers = %q, want none", path, got)
		}
	}
}
