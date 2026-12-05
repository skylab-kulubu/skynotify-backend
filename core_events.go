package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skykit-go/events"
	"github.com/skylab-kulubu/skynotify-backend/internal/coreevents"
)

// eventsEnabledEnv turns the consumer of skynotify.core on with true. Off
// (the default) SkyNotify never connects to RabbitMQ.
const eventsEnabledEnv = "EVENTS_ENABLED"

// eventsConfig is the switch and, when on, the broker (RABBITMQ_*, read by
// skykit-go's events.BrokerFromEnv: host, port, vhost, user, password, TLS).
type eventsConfig struct {
	Enabled bool
	Broker  events.Broker
}

// String is the startup line's summary, never the password.
func (c eventsConfig) String() string {
	if !c.Enabled {
		return "off"
	}
	return c.Broker.String()
}

// eventsConfigFromEnv reads EVENTS_ENABLED (true or false, false when unset)
// and, when on, the broker. An error names the variable, never its value.
func eventsConfigFromEnv(getenv func(string) string) (eventsConfig, error) {
	switch raw := strings.TrimSpace(getenv(eventsEnabledEnv)); raw {
	case "", "false":
		return eventsConfig{}, nil
	case "true":
	default:
		return eventsConfig{}, fmt.Errorf("%s must be true or false", eventsEnabledEnv)
	}
	broker, err := events.BrokerFromEnv(getenv)
	if err != nil {
		return eventsConfig{}, fmt.Errorf("%s=true: %w", eventsEnabledEnv, err)
	}
	broker.ConnectionName = "skynotify-backend"
	return eventsConfig{Enabled: true, Broker: broker}, nil
}

// coreEventsRun is core's events on this task: the consumer of
// skynotify.core (nil when off), its handler, the hourly cleanup of
// consumed_events, and what /v1/metrics shows of them.
type coreEventsRun struct {
	consumer *events.Consumer
	handler  *coreevents.Handler
	cleanup  *events.Retention
	stopped  []stopping
}

// startCoreEvents starts the cleanup of consumed_events always and, with
// EVENTS_ENABLED=true, the consumer of skynotify.core. The consumer connects
// in the background: a broker that is down holds nothing up, the log and
// /v1/metrics say so. Both stop when ctx ends.
func startCoreEvents(ctx context.Context, config eventsConfig, db *pgxpool.Pool) (*coreEventsRun, error) {
	records := events.NewPostgres(db)
	run := &coreEventsRun{cleanup: events.NewRetention(records, eventsLogf)}
	run.stopped = append(run.stopped, stopping{name: "the consumed events cleanup", done: run.cleanup.Run(ctx)})
	if !config.Enabled {
		return run, nil
	}
	run.handler = coreevents.NewHandler(time.Now, eventsLogf)
	consumer, err := events.NewConsumer(config.Broker, records, events.Options{RetryExchange: coreevents.RetryExchange, Logf: eventsLogf})
	if err != nil {
		return nil, err
	}
	if err := consumer.Subscribe(run.handler.Subscription()); err != nil {
		return nil, err
	}
	run.consumer = consumer
	run.stopped = append(run.stopped, stopping{name: "the events consumer", done: consumer.Run(ctx)})
	return run, nil
}

// eventsLogf writes a line of the events packages (a JSON object) at its own
// level: one that says "level":"warn" is a warning, "level":"error" an
// error, the rest info.
func eventsLogf(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	var level struct {
		Level string `json:"level"`
	}
	_ = json.Unmarshal([]byte(line), &level)
	switch level.Level {
	case "error":
		log.Error().Msg(line)
	case "warn":
		log.Warn().Msg(line)
	default:
		log.Info().Msg(line)
	}
}

// Prometheus is the consumer's metrics (enabled 0 when off), the cleanup's
// and the handler's.
func (r *coreEventsRun) Prometheus() string {
	if r == nil {
		return ""
	}
	return r.consumer.Prometheus() + r.cleanup.Prometheus() + r.handler.Prometheus()
}
