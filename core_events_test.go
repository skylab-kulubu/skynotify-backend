package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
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

// The events packages' lines keep their level: a warning stays a warning,
// an error an error, the rest is info.
func TestEventsLogfKeepsTheLevel(t *testing.T) {
	var out bytes.Buffer
	previous := log.Logger
	log.Logger = zerolog.New(&out)
	t.Cleanup(func() { log.Logger = previous })
	for line, want := range map[string]string{
		`{"event":"events_retry","level":"warn","queue":%q}`: "warn",
		`{"event":"x","level":"error","queue":%q}`:           "error",
		`{"event":"events_handled","queue":%q}`:              "info",
		`not json %s`:                                        "info",
	} {
		out.Reset()
		eventsLogf(line, "skynotify.core")
		var got struct {
			Level string `json:"level"`
		}
		if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.Level != want {
			t.Errorf("%s: level %q, want %q (%v)", line, got.Level, want, err)
		}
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

	response, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/metrics", nil))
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
	if response, err := app.Test(request); err != nil || response.StatusCode != fiber.StatusNotFound {
		t.Fatalf("through the ingress: %v %v", response.StatusCode, err)
	}
}
