package main

import (
	"net"
	"strconv"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/internal/accessgate"
	"github.com/skylab-kulubu/skynotify-backend/internal/push"
	"github.com/valyala/fasthttp"
)

// Exercise the real metrics route with an in-memory loopback request and
// the same delivery records the worker leases. No worker or provider runs.
func TestPushMetricsRouteQueue(t *testing.T) {
	w := newPushWorld(t, push.On)
	phone := w.phone(personAyse, "granted")
	scrape := func(mode push.Mode) string {
		t.Helper()
		app := fiber.New()
		var results *push.ResultMetrics
		if mode.Writes() {
			results = &push.ResultMetrics{}
		}
		registerMetricsRoute(app, accessgate.NewMetrics(accessgate.ModeEnforce, accessgate.SourcePostgres),
			push.NewQueueMetrics(w.store, mode), results)
		var req fasthttp.Request
		req.Header.SetMethod(fiber.MethodGet)
		req.SetRequestURI("/v1/metrics")
		var ctx fasthttp.RequestCtx
		ctx.Init(&req, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)}, nil)
		app.Handler()(&ctx)
		body := string(ctx.Response.Body())
		if ctx.Response.StatusCode() != fiber.StatusOK || !strings.Contains(body, "skynotify_account_access_gate_total{") {
			t.Fatal("scrape lost the existing metrics")
		}
		for _, private := range []string{personAyse.String(), phone.String(), "Kodlama Gecesi", "event.door-staff-added"} {
			if strings.Contains(body, private) {
				t.Fatal("push metrics contain a person, device or notification")
			}
		}
		return body
	}
	if strings.Contains(scrape(push.Off), "skynotify_push_") {
		t.Fatal("push metrics appeared with the channel off")
	}
	if body := scrape(push.On); !strings.Contains(body, "\nskynotify_push_pending 0\n") ||
		!strings.Contains(body, "\nskynotify_push_oldest_pending_age_seconds 0\n") {
		t.Fatal("empty queue must report two zero gauges")
	}

	body := joined(recipient(personAyse, "", "push"))
	leased, retry := w.send("leased", body), w.send("retry", body)
	done, expired := w.send("done", body), w.send("expired", body)
	w.app = notificationApp(t, w.store, w.people, push.Validate)
	w.send("validation", body)
	old := w.send("unknown", joined(recipient(personAyse, "")))
	w.exec(`INSERT INTO push_deliveries (notification_id, device_id, user_id, title, body, data, expires_at)
		VALUES ($1, $2, $3, 'old', '', '{}', now() + interval '1 hour')`, old.ID, phone, personAyse)
	w.exec(`UPDATE push_deliveries SET
		created_at = now() - CASE notification_id WHEN $1 THEN interval '1 hour' WHEN $2 THEN interval '5 minutes' ELSE interval '2 hours' END,
		lease_until = CASE WHEN notification_id = $1 THEN now() + interval '1 minute' END,
		next_attempt_at = CASE WHEN notification_id = $2 THEN now() + interval '5 minutes' ELSE next_attempt_at END,
		status = CASE WHEN notification_id = $3 THEN 'sent' ELSE 'pending' END,
		done_at = CASE WHEN notification_id = $3 THEN now() END,
		expires_at = CASE WHEN notification_id = $4 THEN now() ELSE now() + interval '1 hour' END`,
		leased.ID, retry.ID, done.ID, expired.ID)

	for _, tc := range []struct {
		mode      push.Mode
		count     string
		oldestAge int
	}{{push.On, "2", 3600}, {push.Validate, "1", 7200}} {
		text := scrape(tc.mode)
		for _, line := range []string{"skynotify_push_pending " + tc.count,
			`skynotify_push_deliveries_total{result="validated"} 0`, "skynotify_push_apple_auth_errors_total 0"} {
			if strings.Count(text, "\n"+line+"\n") != 1 {
				t.Errorf("%s: expected one sample %q", tc.mode, line)
			}
		}
		_, value, _ := strings.Cut(text, "\nskynotify_push_oldest_pending_age_seconds ")
		value, _, _ = strings.Cut(value, "\n")
		seconds, err := strconv.Atoi(value)
		if err != nil || seconds < tc.oldestAge || seconds >= tc.oldestAge+60 {
			t.Errorf("%s: oldest pending age %q, want about %d seconds", tc.mode, value, tc.oldestAge)
		}
	}
}
