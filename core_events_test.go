package main

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skykit-go/events"
	"github.com/skylab-kulubu/skynotify-backend/internal/accessgate"
)

// EVENTS_ENABLED is true or false; on, the broker's variables are required,
// and an error names the variable, never a value.
func TestEventsConfigFromEnv(t *testing.T) {
	broker := map[string]string{
		"RABBITMQ_HOST":     "rabbitmq",
		"RABBITMQ_USERNAME": "skynotify_a",
		"RABBITMQ_PASSWORD": "s3cret-value",
	}
	for name, tc := range map[string]struct {
		env     map[string]string
		enabled bool
		err     string
	}{
		"unset is off":       {env: map[string]string{}},
		"false is off":       {env: map[string]string{"EVENTS_ENABLED": "false"}},
		"anything else":      {env: map[string]string{"EVENTS_ENABLED": "yes"}, err: "EVENTS_ENABLED must be true or false"},
		"on without a host":  {env: map[string]string{"EVENTS_ENABLED": "true", "RABBITMQ_USERNAME": "u", "RABBITMQ_PASSWORD": "s3cret-value"}, err: "RABBITMQ_HOST"},
		"on without a login": {env: map[string]string{"EVENTS_ENABLED": "true", "RABBITMQ_HOST": "rabbitmq"}, err: "RABBITMQ_USERNAME"},
		"on":                 {env: broker, enabled: true},
	} {
		t.Run(name, func(t *testing.T) {
			env := tc.env
			if tc.enabled {
				env = map[string]string{"EVENTS_ENABLED": "true"}
				for k, v := range broker {
					env[k] = v
				}
			}
			config, err := eventsConfigFromEnv(func(k string) string { return env[k] })
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) || strings.Contains(err.Error(), "s3cret") {
					t.Fatalf("err = %v, want one naming %s and no secret", err, tc.err)
				}
				return
			}
			if err != nil || config.Enabled != tc.enabled {
				t.Fatalf("config %+v, %v", config, err)
			}
			if tc.enabled && (config.Broker.ConnectionName != "skynotify-backend" || strings.Contains(config.String(), "s3cret")) {
				t.Fatalf("broker %s, connection %q", config.String(), config.Broker.ConnectionName)
			}
		})
	}
}

// /v1/metrics answers the Docker network without a token: the gate's
// series, the consumer's (enabled 0 when off) and the cleanup's; through the
// ingress it is a bare 404.
func TestMetricsRoute(t *testing.T) {
	app := fiber.New(fiber.Config{ErrorHandler: errorHandler})
	// Off: no consumer, the cleanup (not run here).
	run := &coreEventsRun{cleanup: events.NewRetention(events.NewPostgres(nil), nil)}
	registerMetricsRoute(app, accessgate.NewMetrics(accessgate.ModeEnforce, accessgate.SourceCompare), run)

	response, err := testFromInside(app, httptest.NewRequest(fiber.MethodGet, "/v1/metrics", nil))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != fiber.StatusOK || !strings.HasPrefix(response.Header.Get(fiber.HeaderContentType), "text/plain; version=0.0.4") {
		t.Fatalf("status %d, %s", response.StatusCode, response.Header.Get(fiber.HeaderContentType))
	}
	for _, want := range []string{
		`skynotify_account_access_gate_total{mode="enforce",source="compare",decision="blocked"} 0`,
		`skynotify_account_access_gate_compare_total{check="request",redis="blocked",postgres="allowed"} 0`,
		"skylab_events_enabled 0",
		"skylab_events_records_deleted_total 0",
	} {
		if !strings.Contains(string(body), want+"\n") {
			t.Errorf("metrics lack %s:\n%s", want, body)
		}
	}
	request := httptest.NewRequest(fiber.MethodGet, "/v1/metrics", nil)
	request.Header.Set("X-Forwarded-For", "203.0.113.9")
	if response, err := testFromInside(app, request); err != nil || response.StatusCode != fiber.StatusNotFound {
		t.Fatalf("through the ingress: %v %v", response.StatusCode, err)
	}
}

func TestErasureSwitches(t *testing.T) {
	for name, tc := range map[string]struct {
		events, erase, publish string
		rejected               bool
	}{
		"all off":          {},
		"plain events":     {events: "true"},
		"consume only":     {"true", "true", "false", false},
		"publish":          {"true", "true", "true", false},
		"without consumer": {"false", "true", "false", true},
		"without erasure":  {"true", "false", "true", true},
		"bad consumption":  {"true", "bad-value", "false", true},
		"bad publishing":   {"true", "true", "bad-value", true},
	} {
		t.Run(name, func(t *testing.T) {
			env := map[string]string{
				"EVENTS_ENABLED": tc.events, "EVENTS_ERASURE_ENABLED": tc.erase, "EVENTS_PUBLISH_ENABLED": tc.publish,
				"RABBITMQ_HOST": "rabbit.invalid", "RABBITMQ_USERNAME": "fixture", "RABBITMQ_PASSWORD": "synthetic",
			}
			cfg, err := eventsConfigFromEnv(func(k string) string { return env[k] })
			if (err != nil) != tc.rejected {
				t.Fatal("unexpected switch validation")
			}
			if err != nil {
				if strings.Contains(err.Error(), "bad-value") {
					t.Fatal("switch value in error")
				}
				return
			}
			if cfg.Enabled != (tc.events == "true") || cfg.Erasure != (tc.erase == "true") || cfg.Publish != (tc.publish == "true") {
				t.Fatal("wrong switches")
			}
		})
	}
}

// One erasure's limit: five minutes unless set, and a delivery's three tries
// within the 30 minutes RabbitMQ gives an unacknowledged one.
func TestErasureTimeout(t *testing.T) {
	delivery := maxErasureTimeout
	for _, wait := range events.DefaultRetryDelays {
		delivery += wait + maxErasureTimeout
	}
	if delivery >= 30*time.Minute {
		t.Errorf("a delivery may take %s before it is acknowledged", delivery)
	}
	for raw, want := range map[string]time.Duration{"": 5 * time.Minute, " 90s ": 90 * time.Second, "9m": 9 * time.Minute} {
		got, err := erasureTimeout(func(name string) string {
			if name != "ACCOUNT_ERASURE_EVENT_TIMEOUT" {
				t.Fatalf("read %s", name)
			}
			return raw
		})
		if err != nil || got != want {
			t.Errorf("%q = %s, %v; want %s", raw, got, err, want)
		}
	}
	for _, raw := range []string{"0", "500ms", "-1m", "9m1s", "soon"} {
		if _, err := erasureTimeout(func(string) string { return raw }); err == nil || !strings.Contains(err.Error(), "ACCOUNT_ERASURE_EVENT_TIMEOUT") {
			t.Errorf("%q: %v", raw, err)
		}
	}
}
