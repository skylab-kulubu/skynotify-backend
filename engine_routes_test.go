package main

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
)

func engineGet(t *testing.T, app *fiber.App, path string, out any) {
	t.Helper()
	response, err := app.Test(httptest.NewRequest(fiber.MethodGet, path, nil))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != fiber.StatusOK {
		t.Fatalf("GET %s = %d %s", path, response.StatusCode, body)
	}
	if err := json.Unmarshal(body, out); err != nil {
		t.Fatalf("GET %s: %v in %s", path, err, body)
	}
}

// The home screen's engine block, on a database of sends that failed every
// way: what a retry would put back is what the sends' own pages say, summed;
// a retry is counted; the paused send and the uncertain rows are there. The
// same numbers are on /v1/metrics, which names nobody and which the ingress
// never reaches.
func TestTheSummaryAndTheMetricsShowTheEngine(t *testing.T) {
	store := retryFixture(t)
	engine := mailer.NewMailer(store, mailer.SMTPConfig{}, mailer.SenderPaused, mailer.WithRateBudget(mailer.RateBudget{PerMinute: 25, PerDay: 9000}))
	app := fiber.New(fiber.Config{ErrorHandler: errorHandler})
	inbox := &handlers.InboxMetrics{}
	registerMetricsRoute(app, engine, inbox)
	api := app.Group("/v1")
	api.Use(func(c fiber.Ctx) error {
		c.Locals("user_id", retrySender)
		c.Locals("roles", []string{"skynotify:access", "skynotify:mails:write", "skynotify:mails:read"})
		return c.Next()
	})
	auth := middlewares.NewAuthMiddleware("skynotify", "http://keycloak.invalid/realms/skylab", middlewares.AudienceOff)
	registerMailTaskRoutes(api, auth, handlers.NewMailHandler(store, engine, noGroups{}))

	var retryable, uncertain int64
	for _, id := range []string{retryMain, retryClasses, retryCancelled, retryCleared, retryOld, retryPaused, retryDone, retrySuppress, retrySingle} {
		var send struct {
			Retryable int64 `json:"retryable"`
			Failures  struct {
				Uncertain int64 `json:"uncertain"`
			} `json:"failures"`
		}
		engineGet(t, app, "/v1/mail_tasks/"+id, &send)
		retryable += send.Retryable
		uncertain += send.Failures.Uncertain
	}
	if retryable == 0 || uncertain == 0 {
		t.Fatalf("the sends' own pages say %d retryable and %d uncertain: the fixture tests nothing", retryable, uncertain)
	}

	var before, after handlers.SendSummary
	engineGet(t, app, "/v1/mail_tasks/summary", &before)
	if before.Engine.RetryableRecipients != retryable || before.Engine.UncertainRecipients != uncertain {
		t.Errorf("engine: %d retryable, %d uncertain; the sends' own pages say %d and %d",
			before.Engine.RetryableRecipients, before.Engine.UncertainRecipients, retryable, uncertain)
	}
	if before.Engine.PausedSends != (handlers.EnginePausedSends{Operator: 1}) || before.Engine.Last24Hours != (handlers.EngineLast24Hours{}) ||
		before.Engine.Budget.Day != (handlers.EngineBudgetWindow{Limit: 9000, BulkLimit: 6300}) {
		t.Errorf("engine %+v", before.Engine)
	}

	if got := retry(t, app, retryMain, ""); got.Requeued != 3 {
		t.Fatalf("retry %+v", got)
	}
	engineGet(t, app, "/v1/mail_tasks/summary", &after)
	if after.Engine.Last24Hours.RetryRequests != 1 || after.Engine.RetryableRecipients != retryable-3 {
		t.Errorf("after a retry of 3: %+v", after.Engine)
	}
	if lanes := after.Engine.Lanes; lanes.Bulk.Pending != 3 || lanes.Bulk.OldestPendingSeconds == nil || lanes.System.OldestPendingSeconds != nil ||
		lanes.Bulk.Pending+lanes.System.Pending != after.QueueCounts.Pending {
		t.Errorf("lanes %+v beside queue_counts %+v", after.Engine.Lanes, after.QueueCounts)
	}

	response, err := testFromInside(app, httptest.NewRequest(fiber.MethodGet, "/v1/metrics", nil))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(response.Body)
	metrics := string(raw)
	if response.StatusCode != fiber.StatusOK || response.Header.Get(fiber.HeaderCacheControl) != "no-store" {
		t.Fatalf("GET /v1/metrics = %d %s", response.StatusCode, response.Header.Get(fiber.HeaderCacheControl))
	}
	for _, want := range []string{
		`skynotify_queue_pending{lane="bulk"} 3`,
		`skynotify_tasks_paused{reason="operator"} 1`,
		`skynotify_budget_limit{window="day"} 9000`,
		`skynotify_inbox_items_written_total{source="notification"} 0`,
		`skynotify_inbox_items_written_total{source="approval"} 0`,
		`skynotify_inbox_items_written_total{source="send"} 0`,
	} {
		if !strings.Contains(metrics, want+"\n") {
			t.Errorf("metrics lack %s:\n%s", want, metrics)
		}
	}
	if found := regexp.MustCompile(`@|[0-9a-f]{8}-[0-9a-f]{4}-`).FindString(metrics); found != "" {
		t.Errorf("the metrics hold %q:\n%s", found, metrics)
	}
	ingress := httptest.NewRequest(fiber.MethodGet, "/v1/metrics", nil)
	ingress.Header.Set("X-Forwarded-For", "203.0.113.9")
	if response, err := testFromInside(app, ingress); err != nil || response.StatusCode != fiber.StatusNotFound {
		t.Fatalf("through the ingress: %v, %v", response, err)
	}
}
