package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/skykit-go/events"
	"github.com/skylab-kulubu/skykit-go/events/outbox"
	"github.com/skylab-kulubu/skykit-go/outboxmetrics"
	"github.com/skylab-kulubu/skynotify-backend/internal/coreevents"
)

// eventsEnabledEnv turns the consumer of skynotify.core on with true. Off
// (the default) SkyNotify never connects to RabbitMQ.
const eventsEnabledEnv = "EVENTS_ENABLED"

// eventsConfig is the switch and, when on, the broker (RABBITMQ_*, read by
// skykit-go's events.BrokerFromEnv: host, port, vhost, user, password, TLS).
type eventsConfig struct {
	Enabled bool
	Erasure bool
	Publish bool
	// ErasureTimeout bounds one erasure, an event's or a replayed line's
	// (ACCOUNT_ERASURE_EVENT_TIMEOUT).
	ErasureTimeout time.Duration
	Broker         events.Broker
}

// erasureTimeoutEnv is how long one erasure may take. A delivery is tried
// three times before it is acknowledged (events.DefaultRetryDelays), and the
// three together stay under RabbitMQ's 30 minutes for an unacknowledged one.
const erasureTimeoutEnv = "ACCOUNT_ERASURE_EVENT_TIMEOUT"

const maxErasureTimeout = 9 * time.Minute

func erasureTimeout(getenv func(string) string) (time.Duration, error) {
	raw := strings.TrimSpace(getenv(erasureTimeoutEnv))
	if raw == "" {
		return coreevents.DefaultErasureTimeout, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < time.Second || d > maxErasureTimeout {
		return 0, fmt.Errorf("%s must be a duration from 1s to 9m", erasureTimeoutEnv)
	}
	return d, nil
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
	var config eventsConfig
	for _, flag := range []struct {
		name   string
		target *bool
	}{
		{eventsEnabledEnv, &config.Enabled},
		{"EVENTS_ERASURE_ENABLED", &config.Erasure},
		{"EVENTS_PUBLISH_ENABLED", &config.Publish},
	} {
		switch strings.TrimSpace(getenv(flag.name)) {
		case "", "false":
		case "true":
			*flag.target = true
		default:
			return eventsConfig{}, fmt.Errorf("%s must be true or false", flag.name)
		}
	}
	if config.Publish && !config.Erasure {
		return eventsConfig{}, fmt.Errorf("EVENTS_PUBLISH_ENABLED requires EVENTS_ERASURE_ENABLED")
	}
	if config.Erasure && !config.Enabled {
		return eventsConfig{}, fmt.Errorf("EVENTS_ERASURE_ENABLED requires EVENTS_ENABLED")
	}
	if !config.Enabled {
		return config, nil
	}
	if config.Erasure {
		timeout, err := erasureTimeout(getenv)
		if err != nil {
			return eventsConfig{}, err
		}
		config.ErasureTimeout = timeout
	}
	broker, err := events.BrokerFromEnv(getenv)
	if err != nil {
		return eventsConfig{}, fmt.Errorf("%s=true: %w", eventsEnabledEnv, err)
	}
	broker.ConnectionName = "skynotify-backend"
	config.Broker = broker
	return config, nil
}

// coreEventsRun is core's events on this task: the consumer of
// skynotify.core (nil when off), its handler, the hourly cleanup of
// consumed_events, and what /v1/metrics shows of them.
type coreEventsRun struct {
	consumer   *events.Consumer
	handler    *coreevents.Handler
	cleanup    *events.Retention
	publishing *events.PublishConnection
	publisher  *events.Publisher
	relay      *outbox.Relay
	gauges     *outboxmetrics.Gauges
	stopped    []stopping
}

// startCoreEvents starts the cleanup of consumed_events always and, with
// EVENTS_ENABLED=true, the consumer of skynotify.core. The consumer connects
// in the background: a broker that is down holds nothing up, the log and
// /v1/metrics say so. Both stop when ctx ends. The consumer's, the cleanup's
// and the handler's lines go to logger (the event's name in msg; the
// consumer's and the handler's with the event's trace_id and span_id).
func startCoreEvents(ctx context.Context, config eventsConfig, db *pgxpool.Pool, logger *slog.Logger, subjects coreevents.ErasureSubjects, claim coreevents.Claim) (*coreEventsRun, error) {
	records := events.NewPostgres(db)
	run := &coreEventsRun{cleanup: events.NewRetention(records, nil)}
	run.cleanup.SetLogger(logger)
	run.stopped = append(run.stopped, stopping{name: "the consumed events cleanup", done: run.cleanup.Run(ctx)})
	if !config.Enabled {
		return run, nil
	}
	run.handler = coreevents.NewHandler(time.Now, logger)
	options := events.Options{RetryExchange: coreevents.RetryExchange, Logger: logger}
	if config.Erasure {
		if subjects == nil || claim == nil {
			return nil, fmt.Errorf("EVENTS_ERASURE_ENABLED needs the account check and CORE_URL")
		}
		// One event at a time. Its block needs another connection to
		// become visible before erasure, even while the receipt is pending.
		if db.Config().MaxConns < 2 {
			return nil, fmt.Errorf("EVENTS_ERASURE_ENABLED needs at least two database connections")
		}
		// None waits in hand either: its 30 minutes would run meanwhile.
		options.Prefetch, options.Concurrency = 1, 1
		box, err := outbox.New(coreevents.ReplyTable)
		if err != nil {
			return nil, err
		}
		query, err := outboxmetrics.Query([]outboxmetrics.Source{box.Source()})
		if err != nil {
			return nil, err
		}
		metric := box.Metric()
		metric.NoAge = !config.Publish
		run.gauges = outboxmetrics.NewGauges(outboxmetrics.PostgresReader(db, query), outboxmetrics.GaugeOptions{Outboxes: []outboxmetrics.Outbox{metric}})
		if config.Publish {
			// Delayed retries share this publishing connection. The
			// consumer's own connection is free to keep acknowledging.
			run.publishing = events.NewPublishConnection(config.Broker)
			options.Publishing = run.publishing
			run.publisher = events.NewPublisher(run.publishing, coreevents.ReplyExchange, "skynotify")
			run.relay = outbox.NewRelay(db, box, run.publisher, outbox.RelayOptions{Logger: logger})
		}
		run.handler.WithErasure(subjects, claim, run.relay).WithErasureTimeout(config.ErasureTimeout)
	}
	consumer, err := events.NewConsumer(config.Broker, coreevents.Records{Store: records}, options)
	if err != nil {
		return nil, err
	}
	if err := consumer.Subscribe(run.handler.Subscription()); err != nil {
		return nil, err
	}
	if run.gauges != nil {
		run.stopped = append(run.stopped, stopping{name: "the erasure reply metrics", done: run.gauges.Maintain(ctx, 0, nil)})
	}
	if run.relay != nil {
		run.stopped = append(run.stopped, stopping{name: "the erasure reply publisher", done: run.relay.Run(ctx)})
	}
	run.consumer = consumer
	run.stopped = append(run.stopped, stopping{name: "the events consumer", done: consumer.Run(ctx)})
	return run, nil
}

// Prometheus is the consumer's metrics (enabled 0 when off), the cleanup's
// and the handler's.
func (r *coreEventsRun) Prometheus() string {
	if r == nil {
		return ""
	}
	return r.consumer.Prometheus() + r.cleanup.Prometheus() + r.handler.Prometheus() + r.gauges.Prometheus() + r.relay.Prometheus()
}

// closePublishing runs after both the consumer and relay have stopped.
func (r *coreEventsRun) closePublishing() {
	r.publisher.Close()
	r.publishing.Close()
}
