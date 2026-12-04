package main

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/internal/health"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/internal/oidc/oidctest"
)

// readyOf is /ready (?gate=skip, the container's health check, too) of
// public routes whose readiness has the token issuer check against realmURL,
// as main builds it.
func readyOf(t *testing.T, realmURL string) func(path string) int {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	readiness := health.NewReadiness(nil, health.Options{Gate: middlewares.StartIssuerCheck(ctx, realmURL)})
	app := fiber.New(fiber.Config{ErrorHandler: errorHandler})
	registerPublicRoutes(app, nil, readiness)
	return func(path string) int {
		response, err := app.Test(httptest.NewRequest(fiber.MethodGet, path, nil))
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode
	}
}

// KEYCLOAK_REALM_URL not the realm's issuer (OpenID Connect Discovery §4.3):
// every token would be refused, so the task is not ready, the container's
// health check included.
func TestReadyRedWhenTheRealmNamesAnotherIssuer(t *testing.T) {
	realm := oidctest.NewRealm(t, "skylab")
	realm.PublishIssuer("https://e.yildizskylab.com/realms/e-skylab")
	ready := readyOf(t, realm.URL)
	deadline := time.Now().Add(5 * time.Second)
	for ready("/ready") != fiber.StatusServiceUnavailable {
		if time.Now().After(deadline) {
			t.Fatal("/ready stayed ready with another issuer published")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if status := ready("/ready?gate=skip"); status != fiber.StatusServiceUnavailable {
		t.Fatalf("the container's health check: %d", status)
	}
}

// The realm's own issuer, or a realm that does not answer at start (asked
// again in the background), leaves the task ready.
func TestReadyWithTheRealmsIssuerOrTheRealmDown(t *testing.T) {
	matching := oidctest.NewRealm(t, "skylab")
	down := oidctest.NewRealm(t, "skylab")
	down.SetDown(true)
	for name, realmURL := range map[string]string{"matching": matching.URL, "down": down.URL, "unreachable": "http://127.0.0.1:1/realms/skylab"} {
		t.Run(name, func(t *testing.T) {
			ready := readyOf(t, realmURL)
			for i := 0; i < 20; i++ {
				if status := ready("/ready"); status != fiber.StatusNoContent {
					t.Fatalf("status %d", status)
				}
				time.Sleep(5 * time.Millisecond)
			}
		})
	}
}
