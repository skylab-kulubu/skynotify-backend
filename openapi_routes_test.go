package main

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/docs"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/internal/push"
	"github.com/skylab-kulubu/skynotify-backend/internal/tracking"
	"github.com/skylab-kulubu/skynotify-backend/internal/unsubscribe"
)

// The edge strips this prefix before a request reaches SkyNotify; the
// document's servers carry it.
const edgePrefix = "/api/skynotify"

// undocumentedRoutes are the routes the API reference leaves out on purpose
// (ADR-0102), each by name: Prometheus' metrics, on the Docker
// network alone, as core's. The document itself is in the reference, under
// Durum, as core's is. Every other route is in docs/openapi.json.
var undocumentedRoutes = map[string]bool{
	"GET /v1/metrics": true,
}

// allRoutes registers every route main registers, with handlers that are
// never called.
func allRoutes(t *testing.T) *fiber.App {
	t.Helper()
	app := fiber.New(fiber.Config{ErrorHandler: errorHandler})
	auth := middlewares.NewAuthMiddleware("skynotify", "https://e.example.test/realms/test", middlewares.AudienceOff)
	handlers.NewTrackingPublicHandler(nil, tracking.Config{}).Register(app)
	handlers.NewUnsubscribePublicHandler(nil, unsubscribe.Config{}).Register(app)
	registerPublicRoutes(app, nil, nil)
	registerMetricsRoute(app)
	registerServiceRoutes(app, handlers.AccountErasureHandler{}, handlers.TrackingWithdrawalHandler{})
	registerPersonAndAPIRoutes(app, auth, nil, nil, apiHandlers{
		inbox:         handlers.NewInboxHandler(nil),
		device:        handlers.NewDeviceHandler(nil),
		emailDelivery: handlers.NewEmailDeliveryHandler(nil),
		team:          handlers.NewTeamMailHandler(nil, nil),
		template:      handlers.NewTemplateHandler(nil),
		list:          handlers.NewListHandler(nil, nil),
		mail:          handlers.NewMailHandler(nil, nil, nil),
		approval:      handlers.NewMailApprovalHandler(nil, nil, nil, handlers.MailApprovalOptions{}),
		notification:  handlers.NewNotificationHandler(nil, nil, nil, push.Off),
		suppression:   handlers.NewSuppressionHandler(nil),
		newsSend:      handlers.NewNewsSendHandler(nil, nil, nil, nil, handlers.NewsSendOptions{}),
	})
	return app
}

var routeParam = regexp.MustCompile(`:([A-Za-z0-9_]+)`)

// registeredOperations lists "METHOD /path" of every route, in the
// document's form ({id}); HEAD only where it was registered on its own.
func registeredOperations(app *fiber.App) map[string]bool {
	ops := map[string]bool{}
	for _, r := range app.GetRoutes(true) {
		if r.Method == fiber.MethodConnect || r.Method == fiber.MethodOptions || r.Method == fiber.MethodTrace {
			continue
		}
		path := strings.TrimSuffix(r.Path, "/")
		if path == "" {
			path = "/"
		}
		path = routeParam.ReplaceAllString(path, "{$1}")
		ops[r.Method+" "+path] = true
	}
	return ops
}

// documentedOperations lists "METHOD /path" of every operation in the served
// document, as SkyNotify sees the path (the edge prefix taken off the server).
func documentedOperations(t *testing.T) map[string]bool {
	t.Helper()
	var document struct {
		Servers []struct {
			URL string `json:"url"`
		} `json:"servers"`
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(docs.OpenAPI, &document); err != nil {
		t.Fatal(err)
	}
	if len(document.Servers) != 1 {
		t.Fatalf("servers = %+v, want one", document.Servers)
	}
	ops := map[string]bool{}
	for path, item := range document.Paths {
		server := document.Servers[0].URL
		if raw, ok := item["servers"]; ok {
			var servers []struct {
				URL string `json:"url"`
			}
			if err := json.Unmarshal(raw, &servers); err != nil || len(servers) != 1 {
				t.Fatalf("%s servers = %s", path, raw)
			}
			server = servers[0].URL
		}
		base, ok := strings.CutPrefix(server, edgePrefix)
		if !ok {
			t.Fatalf("%s: server %s is not under %s", path, server, edgePrefix)
		}
		for method := range item {
			switch method {
			case "get", "put", "post", "delete", "patch", "head":
				ops[strings.ToUpper(method)+" "+base+path] = true
			}
		}
	}
	return ops
}

// Every route is in the API reference, or named in undocumentedRoutes; every
// documented operation is a route (ADR-0102). HEAD next to a GET is Fiber's
// own and need not be documented.
func TestEveryRouteIsDocumented(t *testing.T) {
	registered := registeredOperations(allRoutes(t))
	documented := documentedOperations(t)

	var missing, stale []string
	for op := range registered {
		if documented[op] || undocumentedRoutes[op] {
			continue
		}
		if path, ok := strings.CutPrefix(op, "HEAD "); ok && registered["GET "+path] {
			continue
		}
		missing = append(missing, op)
	}
	for op := range documented {
		if !registered[op] {
			stale = append(stale, op)
		}
	}
	for op := range undocumentedRoutes {
		if !registered[op] {
			stale = append(stale, op+" (undocumentedRoutes)")
		}
	}
	sort.Strings(missing)
	sort.Strings(stale)
	if len(missing) > 0 {
		t.Errorf("routes missing from docs/openapi.json (annotate them and run make docs):\n%s", strings.Join(missing, "\n"))
	}
	if len(stale) > 0 {
		t.Errorf("documented but not registered:\n%s", strings.Join(stale, "\n"))
	}
}
