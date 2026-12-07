package main

import (
	"context"
	"io"
	"log/slog"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/recover"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skykit-go/obs"
	"github.com/skylab-kulubu/skykit-go/obs/zerologobs"
)

// serviceName is SkyNotify's name in its log lines and traces when
// OTEL_SERVICE_NAME is not set (the image sets it to the same).
const serviceName = "skynotify-backend"

// setupLogging points both of SkyNotify's loggers at w (stdout) with the
// internal observability contract's fields (§2.1): zerolog's global logger,
// which SkyNotify's own code writes with, and slog's default, which
// skykit-go's packages (the access line, the events consumer) write with.
// Both write time (UTC, ms), level (lower case), msg and service, and
// request_id, trace_id and span_id from the line's context
// (log.Info().Ctx(c.Context()), slog.InfoContext). It returns the slog
// logger.
func setupLogging(w io.Writer) *slog.Logger {
	log.Logger = zerologobs.New(w, serviceName)
	logger := slog.New(obs.NewLogHandler(w, obs.LogOptions{Service: serviceName}))
	slog.SetDefault(logger)
	return logger
}

// newApp is the server's Fiber app with the middlewares every request goes
// through, in this order: obs's (X-Request-Id, traceparent, the server span,
// the access line, the RED histogram), first, so that it sees the 500 of a
// panic recover answers; then recover. The health checks and /v1/metrics
// get their X-Request-Id but no access line, span or measurement
// (obs.DefaultSkip: /health, /ready, /v1/metrics).
func newApp(vld fiber.StructValidator, trustedProxies []string, httpObs *obs.HTTP) *fiber.App {
	app := fiber.New(newFiberConfig(vld, trustedProxies))
	app.Use(httpObs.Middleware())
	app.Use(recover.New())
	return app
}

// tracingFlushTimeout caps the trace exporter's flush at shutdown. It runs
// last in shutdownPlan.Close, so the shutdown's own deadline (shutdownTimeout)
// bounds it as well: it never adds to the budget.
const tracingFlushTimeout = 5 * time.Second

// tracingClosing is the trace provider's shutdown (obs.Setup's) as the last
// of shutdown's closings: the spans still buffered go out (to nowhere
// without an exporter); a failure is a warning.
func tracingClosing(shutdown func(context.Context) error) closing {
	return closing{name: "the trace exporter", close: func() {
		ctx, cancel := context.WithTimeout(context.Background(), tracingFlushTimeout)
		defer cancel()
		if err := shutdown(ctx); err != nil {
			slog.Warn("OpenTelemetry shutdown", "error", err.Error())
		}
	}}
}

// runtimeMetrics are the Go runtime's and the process's families (go_*,
// process_*) on /v1/metrics.
type runtimeMetrics struct{}

func (runtimeMetrics) Prometheus() string { return obs.RuntimePrometheus() }
