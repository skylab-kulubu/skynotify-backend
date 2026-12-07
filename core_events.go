package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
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
// /v1/metrics say so. Both stop when ctx ends. The consumer's and the
// cleanup's lines go to logger (the event's name in msg; the consumer's with
// its span's trace_id and span_id); the handler's own line to eventsLogf.
func startCoreEvents(ctx context.Context, config eventsConfig, db *pgxpool.Pool, logger *slog.Logger) (*coreEventsRun, error) {
	records := events.NewPostgres(db)
	run := &coreEventsRun{cleanup: events.NewRetention(records, nil)}
	run.cleanup.SetLogger(logger)
	run.stopped = append(run.stopped, stopping{name: "the consumed events cleanup", done: run.cleanup.Run(ctx)})
	if !config.Enabled {
		return run, nil
	}
	run.handler = coreevents.NewHandler(time.Now, eventsLogf)
	consumer, err := events.NewConsumer(config.Broker, records, events.Options{RetryExchange: coreevents.RetryExchange, Logger: logger})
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

// eventsLogf writes a JSON line of SkyNotify's events handler (its logf) at
// its own level: one that says "level":"warn" is a warning, "level":"error"
// an error, the rest info. The object's members become the log line's own
// and its event the message (as skykit-go's slog lines have it); a line that
// is not a JSON object is the message as it is.
func eventsLogf(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	var fields map[string]any
	if err := json.Unmarshal([]byte(line), &fields); err != nil || fields == nil {
		log.Info().Msg(line)
		return
	}
	level, _ := fields["level"].(string)
	delete(fields, "level")
	event := log.Info()
	switch level {
	case "error":
		event = log.Error()
	case "warn":
		event = log.Warn()
	}
	msg, _ := fields["event"].(string)
	event.Fields(fields).Msg(msg)
}

// Prometheus is the consumer's metrics (enabled 0 when off), the cleanup's
// and the handler's.
func (r *coreEventsRun) Prometheus() string {
	if r == nil {
		return ""
	}
	return r.consumer.Prometheus() + r.cleanup.Prometheus() + r.handler.Prometheus()
}
