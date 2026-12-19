package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skykit-go/obs"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/consent"
	"github.com/skylab-kulubu/skynotify-backend/internal/coremembers"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/keycloak"
	"github.com/skylab-kulubu/skynotify-backend/internal/news"
	"github.com/skylab-kulubu/skynotify-backend/internal/teams"
	"github.com/skylab-kulubu/skynotify-backend/internal/tracking"
	"github.com/skylab-kulubu/skynotify-backend/internal/unsubscribe"
	"go.opentelemetry.io/otel"
)

// setupTracing installs the process's tracer provider as main does (no
// OTEL_EXPORTER_OTLP_ENDPOINT: no exporter, ids still made).
var setupTracing = sync.OnceValue(func() error {
	_, err := obs.Setup(context.Background(), obs.Config{ServiceName: serviceName})
	return err
})

// rejectingAuth answers every /v1 request 401 before its route, as the
// real Authenticate does for a missing token.
type rejectingAuth struct{ routeTestAuth }

func (rejectingAuth) Authenticate(fiber.Ctx) error { return apperrors.ErrUnauthorized }

// accessLines are the access lines (msg "http request") the sink holds.
func accessLines(t *testing.T, sink *lockedBuffer) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, raw := range strings.Split(strings.TrimSpace(sink.String()), "\n") {
		if raw == "" {
			continue
		}
		var line map[string]any
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatalf("not a JSON line: %q", raw)
		}
		if line["msg"] == "http request" {
			lines = append(lines, line)
		}
	}
	return lines
}

var traceIDFormat = regexp.MustCompile(`^[0-9a-f]{32}$`)

// The server's app (newApp): obs's middleware first, then recover. Every
// request gets a valid X-Request-Id (the caller's when it is valid) and one
// access line with the route's template — the route a middleware answered
// for (/v1's 401), the Use prefix of the tracking and unsubscribe catch-alls
// — never the path with its tokens or the query. The health checks and the
// metrics route write none, and /v1/metrics carries the RED histogram and
// the Go runtime's families.
func TestTheServerAppLogsMeasuresAndTracesEveryRequestByItsRoute(t *testing.T) {
	if err := setupTracing(); err != nil {
		t.Fatal(err)
	}
	sink := &lockedBuffer{}
	httpObs := obs.NewHTTP(obs.HTTPOptions{Logger: slog.New(obs.NewLogHandler(sink, obs.LogOptions{Service: serviceName}))})
	app := newApp(nil, nil, httpObs)
	handlers.NewTrackingPublicHandler(nil, tracking.Config{}).Register(app)
	handlers.NewUnsubscribePublicHandler(nil, unsubscribe.Config{}).Register(app)
	registerPublicRoutes(app, nil, nil)
	registerMetricsRoute(app, httpObs, runtimeMetrics{})
	api := protectedAPI(app, &rejectingAuth{}, nil)
	api.Get("/templates/:id", func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusNoContent) })
	app.Get("/boom", func(fiber.Ctx) error { panic("boom") })

	const token = "c2VjcmV0LXRva2VuLXZhbHVl"
	const incomingTrace = "4bf92f3577b34da6a3ce929d0e0e4736"
	for _, c := range []struct {
		name, method, target, requestID, traceparent string
		status                                       int
		route, level                                 string
	}{
		{name: "tracking pixel", method: fiber.MethodGet, target: "/t/o/" + token + "?u=ayse@example.com", requestID: "abc-123.X_y", status: fiber.StatusOK, route: "/t/o/:rt", level: "info"},
		{name: "tracking catch-all", method: fiber.MethodPost, target: "/t/o", status: fiber.StatusOK, route: "/t/o", level: "info"},
		{name: "click catch-all", method: fiber.MethodGet, target: "/t/c/" + token, status: fiber.StatusNotFound, route: "/t/c", level: "info"},
		{name: "unsubscribe catch-all", method: fiber.MethodPut, target: "/u/" + token, status: fiber.StatusMethodNotAllowed, route: "/u", level: "info"},
		{name: "401 before the route", method: fiber.MethodGet, target: "/v1/templates/" + uuid.NewString(), requestID: "<script>bad id", traceparent: "00-" + incomingTrace + "-00f067aa0ba902b7-01", status: fiber.StatusUnauthorized, route: "/v1/templates/:id", level: "info"},
		{name: "no route", method: fiber.MethodGet, target: "/nowhere/" + token, status: fiber.StatusNotFound, route: obs.UnmatchedRoute, level: "info"},
		{name: "recovered panic", method: fiber.MethodGet, target: "/boom", status: fiber.StatusInternalServerError, route: "/boom", level: "error"},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := len(accessLines(t, sink))
			request := httptest.NewRequest(c.method, c.target, nil)
			if c.requestID != "" {
				request.Header.Set(obs.RequestIDHeader, c.requestID)
			}
			if c.traceparent != "" {
				request.Header.Set("traceparent", c.traceparent)
			}
			response, err := app.Test(request)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, response.Body)
			response.Body.Close()
			if response.StatusCode != c.status {
				t.Fatalf("status = %d, want %d", response.StatusCode, c.status)
			}
			id := response.Header.Get(obs.RequestIDHeader)
			switch {
			case !obs.ValidRequestID(id):
				t.Fatalf("X-Request-Id = %q", id)
			case obs.ValidRequestID(c.requestID) && id != c.requestID:
				t.Fatalf("X-Request-Id = %q, want the caller's %q", id, c.requestID)
			case c.requestID != "" && !obs.ValidRequestID(c.requestID) && id == c.requestID:
				t.Fatal("an invalid X-Request-Id was taken")
			}
			lines := accessLines(t, sink)
			if len(lines) != before+1 {
				t.Fatalf("access lines = %d, want %d: %s", len(lines), before+1, sink.String())
			}
			line := lines[len(lines)-1]
			if line["route"] != c.route || line["status"] != float64(c.status) || line["level"] != c.level ||
				line["method"] != c.method || line["request_id"] != id || line["service"] != serviceName {
				t.Fatalf("access line = %v", line)
			}
			traceID, _ := line["trace_id"].(string)
			if !traceIDFormat.MatchString(traceID) || (c.traceparent != "" && traceID != incomingTrace) {
				t.Fatalf("trace_id = %q", traceID)
			}
		})
	}

	logs := sink.String()
	for _, leak := range []string{token, "ayse", "example.com", "?u=", "/nowhere"} {
		if strings.Contains(logs, leak) {
			t.Errorf("the log carries %q: %s", leak, logs)
		}
	}

	before := len(accessLines(t, sink))
	for _, target := range []string{"/health", "/ready?gate=skip", "/ready", "/v1/metrics"} {
		response, err := testFromInside(app, httptest.NewRequest(fiber.MethodGet, target, nil))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if !obs.ValidRequestID(response.Header.Get(obs.RequestIDHeader)) {
			t.Errorf("GET %s: no X-Request-Id", target)
		}
		if target != "/v1/metrics" {
			continue
		}
		metrics := string(body)
		for _, want := range []string{
			`http_server_request_duration_seconds_bucket{method="GET",route="/t/o/:rt",status_code="200",le="0.005"}`,
			`http_server_request_duration_seconds_count{method="GET",route="/v1/templates/:id",status_code="401"} 1`,
			`http_server_request_duration_seconds_count{method="POST",route="/t/o",status_code="200"} 1`,
			"# TYPE http_server_active_requests gauge",
			"# TYPE go_goroutines gauge",
		} {
			if !strings.Contains(metrics, want) {
				t.Errorf("/v1/metrics has no %q", want)
			}
		}
		for _, leak := range []string{token, "/health", "/ready", "/v1/metrics", "/nowhere"} {
			if strings.Contains(metrics, `route="`+leak) {
				t.Errorf("/v1/metrics labels %q", leak)
			}
		}
	}
	if after := len(accessLines(t, sink)); after != before {
		t.Fatalf("the health checks and the metrics route wrote %d access lines: %s", after-before, sink.String())
	}
}

// SkyNotify's zerolog lines follow the contract (§2.1): time in UTC with
// milliseconds, level in lower case, msg, service, and the request's and the
// trace's ids from the event's context.
func TestTheServiceLoggerWritesTheContractsFields(t *testing.T) {
	if err := setupTracing(); err != nil {
		t.Fatal(err)
	}
	previous, previousSlog := log.Logger, slog.Default()
	t.Cleanup(func() { log.Logger = previous; slog.SetDefault(previousSlog) })
	sink := &lockedBuffer{}
	slogger := setupLogging(sink)

	ctx, span := otel.Tracer("test").Start(obs.WithRequestID(context.Background(), "req-1"), "work")
	defer span.End()
	log.Warn().Ctx(ctx).Str("event", "zerolog_line").Msg("a zerolog line")
	slogger.InfoContext(ctx, "a slog line")
	slog.InfoContext(ctx, "the default slog line")

	lines := strings.Split(strings.TrimSpace(sink.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("lines = %q", lines)
	}
	timeFormat := regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$`)
	for i, want := range []struct{ level, msg string }{{"warn", "a zerolog line"}, {"info", "a slog line"}, {"info", "the default slog line"}} {
		var line map[string]any
		if err := json.Unmarshal([]byte(lines[i]), &line); err != nil {
			t.Fatalf("not JSON: %q", lines[i])
		}
		if line["level"] != want.level || line["msg"] != want.msg || line["service"] != serviceName ||
			line["request_id"] != "req-1" || line["trace_id"] != span.SpanContext().TraceID().String() ||
			line["span_id"] != span.SpanContext().SpanID().String() {
			t.Errorf("line %d = %v", i, line)
		}
		if s, _ := line["time"].(string); !timeFormat.MatchString(s) {
			t.Errorf("line %d time = %q", i, line["time"])
		}
		if _, ok := line["message"]; ok {
			t.Errorf("line %d still has message: %v", i, line)
		}
	}
}

// staticTokens is a service account token source for the clients below.
type staticTokens struct{}

func (staticTokens) ServiceToken(context.Context) (string, error) { return "service-token", nil }

// Every client SkyNotify calls our own services with (core, the CMS,
// Keycloak) carries the request's id and the trace on to them: X-Request-Id
// and a traceparent of the caller's trace.
func TestOutgoingClientsCarryTheRequestIDAndTheTrace(t *testing.T) {
	if err := setupTracing(); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	got := map[string]http.Header{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got[r.URL.Path] = r.Header.Clone()
		mu.Unlock()
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)

	ctx, span := otel.Tracer("test").Start(obs.WithRequestID(context.Background(), "req-out"), "handler")
	defer span.End()
	calls := map[string]func(){
		"consent":     func() { _, _ = consent.NewClient(server.URL, staticTokens{}, nil).Audience(ctx, "duyuru") },
		"coremembers": func() { _, _ = coremembers.NewClient(server.URL, staticTokens{}, nil).Member(ctx, uuid.NewString()) },
		"teams":       func() { _, _ = teams.NewCore(server.URL, staticTokens{}, nil).LedNow(ctx, uuid.NewString()) },
		"news core": func() {
			_, _, _ = news.NewCore(server.URL, staticTokens{}, nil).Count(ctx, news.AudienceRequest{Type: "all"})
		},
		"news cms": func() { _, _ = news.NewCMS(server.URL, nil).Get(ctx, "haber") },
		"tracking": func() {
			_, _ = tracking.NewCoreClient(server.URL, staticTokens{}, nil).Resolve(ctx, []uuid.UUID{uuid.New()})
		},
		"keycloak": func() {
			_, _ = keycloak.NewClient(server.URL+"/realms/e-skylab", "", "skynotify-backend", "secret").ServiceToken(ctx)
		},
	}
	for name, call := range calls {
		mu.Lock()
		got = map[string]http.Header{}
		mu.Unlock()
		call()
		mu.Lock()
		if len(got) == 0 {
			t.Errorf("%s: no request reached the server", name)
		}
		for path, header := range got {
			traceparent := header.Get("traceparent")
			if header.Get(obs.RequestIDHeader) != "req-out" ||
				!strings.HasPrefix(traceparent, "00-"+span.SpanContext().TraceID().String()+"-") {
				t.Errorf("%s %s: X-Request-Id %q traceparent %q", name, path, header.Get(obs.RequestIDHeader), traceparent)
			}
		}
		mu.Unlock()
	}
}

// serve writes nothing but log lines to stdout: Fiber's startup banner,
// which is not JSON, is off.
func TestServeWritesNoStartupBanner(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stdout
	os.Stdout = writer
	restored := false
	restore := func() {
		if !restored {
			os.Stdout = previous
			_ = writer.Close()
			restored = true
		}
	}
	t.Cleanup(restore)

	app := fiber.New()
	app.Get("/up", func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusNoContent) })
	ln := listen(t)
	signal, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- serve(signal, app, ln, shutdownPlan{HTTPDrain: time.Second, Total: 2 * time.Second}) }()
	for i := 0; ; i++ {
		response, err := http.Get("http://" + ln.Addr().String() + "/up")
		if err == nil {
			response.Body.Close()
			break
		}
		if i == 50 {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	stop()
	if err := <-served; err != nil {
		t.Fatal(err)
	}
	restore()
	out, _ := io.ReadAll(reader)
	if len(out) != 0 {
		t.Fatalf("serve wrote to stdout: %q", out)
	}
}

// The trace exporter's flush is the last thing shutdown closes, so it is
// bounded by the shutdown's own budget (closeBy's deadline), never added
// after it; its own wait is capped too.
func TestTracingIsFlushedWithinTheShutdownBudget(t *testing.T) {
	var got context.Context
	closer := tracingClosing(func(ctx context.Context) error {
		got = ctx
		return errors.New("exporter unreachable")
	})
	closer.close()
	deadline, ok := got.Deadline()
	if !ok || time.Until(deadline) > tracingFlushTimeout {
		t.Fatalf("flush context deadline %v (set %v)", deadline, ok)
	}

	// A flush that hangs is left behind at the shutdown's deadline.
	var log lines
	start := time.Now()
	closeBy([]closing{tracingClosing(func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })},
		time.Now().Add(50*time.Millisecond), log.logf)
	if time.Since(start) > time.Second || !log.has("the trace exporter") {
		t.Fatalf("closeBy waited %s or named no trace exporter", time.Since(start))
	}
}

// A 5xx's line says what it is (msg), as every line does.
func TestAServerErrorIsLoggedWithAMessage(t *testing.T) {
	sink := &lockedBuffer{}
	previous := log.Logger
	log.Logger = zerolog.New(sink)
	t.Cleanup(func() { log.Logger = previous })

	app := fiber.New(fiber.Config{ErrorHandler: errorHandler})
	app.Get("/fails", func(fiber.Ctx) error { return errors.New("boom") })
	response, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/fails", nil))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	var line map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(sink.String())), &line); err != nil {
		t.Fatalf("%v: %q", err, sink.String())
	}
	if line["level"] != "error" || line[zerolog.MessageFieldName] == nil || line[zerolog.MessageFieldName] == "" {
		t.Fatalf("5xx line = %v", line)
	}
}
