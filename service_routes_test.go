package main

import (
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/erasuretoken"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
)

// The service routes core calls (account erasure, tracking withdrawal) are
// public /v1 routes guarded by an application permission: a service
// account's token with the route's role. They have no skynotify:access and
// their own token rules, so they must answer before /v1's chain runs.

type serviceRoutes struct {
	route      *erasureRoute
	erasure    handlers.AccountErasureHandler
	withdrawal handlers.TrackingWithdrawalHandler
}

// newServiceRoutes builds both handlers; a finished receipt makes every
// erasure command a cheap 200 that erases nothing.
func newServiceRoutes(t *testing.T) *serviceRoutes {
	t.Helper()
	keycloak := newErasureKeycloak(t)
	tokens := erasuretoken.Config{Issuer: erasureIssuer, JWKSURL: keycloak.jwksURL, ResourceClient: "skynotify"}
	withdraw := tokens
	withdraw.CallerClientID = erasuretoken.WithdrawCallerClientID
	withdraw.Role = erasuretoken.WithdrawRole
	store := &erasureStoreStub{receipt: &database.AccountErasureReceipt{CompletedAt: time.Now().UTC(), Counts: []byte(`{}`)}}
	return &serviceRoutes{
		route:      &erasureRoute{keycloak: keycloak},
		erasure:    handlers.NewAccountErasureHandler(store, erasuretoken.NewVerifier(tokens), nil, nil),
		withdrawal: handlers.NewTrackingWithdrawalHandler(erasuretoken.NewVerifier(withdraw), nil),
	}
}

func (s *serviceRoutes) erase(t *testing.T) erasureAnswer {
	t.Helper()
	requestID := uuid.New()
	return s.route.put(t, "/v1/account-erasures/"+requestID.String(), s.route.keycloak.token(t, s.route.keycloak.claims()),
		fiber.MIMEApplicationJSON, erasureCommandBody(requestID, erasureSubject), nil)
}

func (s *serviceRoutes) withdraw(t *testing.T) erasureAnswer {
	t.Helper()
	return s.route.put(t, "/v1/tracking-withdrawals/"+withdrawalSubject, s.route.keycloak.token(t, coreClaims(s.route.keycloak)), "", nil, nil)
}

// main registers the service routes before /v1's skynotify:access chain;
// registered after it, core-erasure's and core's calls would never reach
// them (here the chain's realm does not even answer).
func TestServiceRoutesAnswerBeforeTheV1Chain(t *testing.T) {
	captureLogs(t)
	auth := middlewares.NewAuthMiddleware("skynotify", "http://userinfo.invalid", middlewares.AudienceOff)

	s := newServiceRoutes(t)
	s.route.app = fiber.New(fiber.Config{ErrorHandler: errorHandler})
	registerServiceRoutes(s.route.app, s.erasure, s.withdrawal)
	protectedAPI(s.route.app, auth, nil)
	if answer := s.erase(t); answer.status != fiber.StatusOK {
		t.Fatalf("erasure = %d %s, want 200", answer.status, answer.body)
	}
	if answer := s.withdraw(t); answer.status != fiber.StatusNoContent {
		t.Fatalf("withdrawal = %d %s, want 204", answer.status, answer.body)
	}

	// The trap the order avoids.
	late := newServiceRoutes(t)
	late.route.app = fiber.New(fiber.Config{ErrorHandler: errorHandler})
	protectedAPI(late.route.app, auth, nil)
	registerServiceRoutes(late.route.app, late.erasure, late.withdrawal)
	if answer := late.erase(t); answer.status == fiber.StatusOK {
		t.Fatal("registered after /v1's chain, the erasure route still answered: the test proves nothing")
	}
}

// Each calling client has a budget a minute: past it 429 with a fixed code
// and Retry-After, which core's jobs retry; the next minute it is whole again.
func TestServiceRoutesBudgetEachCaller(t *testing.T) {
	captureLogs(t)
	now := time.Date(2026, 12, 3, 22, 0, 10, 0, time.UTC)
	clock := func() time.Time { return now }

	s := newServiceRoutes(t)
	handlers.SetServiceRouteClock(s.erasure.Budget(), clock)
	handlers.SetServiceRouteClock(s.withdrawal.Budget(), clock)
	s.route.app = fiber.New(fiber.Config{ErrorHandler: errorHandler})
	registerServiceRoutes(s.route.app, s.erasure, s.withdrawal)

	for name, call := range map[string]struct {
		send  func(*testing.T) erasureAnswer
		limit int
		ok    int
		code  string
	}{
		"erasure":    {s.erase, handlers.ErasureCallsPerMinute, fiber.StatusOK, "erasure_rate_limited"},
		"withdrawal": {s.withdraw, handlers.WithdrawalCallsPerMinute, fiber.StatusNoContent, "withdrawal_rate_limited"},
	} {
		t.Run(name, func(t *testing.T) {
			now = time.Date(2026, 12, 3, 22, 0, 10, 0, time.UTC)
			for i := 0; i < call.limit; i++ {
				if answer := call.send(t); answer.status != call.ok {
					t.Fatalf("call %d = %d %s", i+1, answer.status, answer.body)
				}
			}
			answer := call.send(t)
			assertErasureProblem(t, answer, fiber.StatusTooManyRequests, call.code)
			if answer.header.Get(fiber.HeaderRetryAfter) == "" {
				t.Error("429 without Retry-After")
			}
			now = now.Add(time.Minute)
			if answer := call.send(t); answer.status != call.ok {
				t.Fatalf("next minute = %d %s", answer.status, answer.body)
			}
		})
	}

	// A refused token spends nothing: only a proven caller has a budget.
	now = now.Add(time.Minute)
	for i := 0; i < handlers.ErasureCallsPerMinute+5; i++ {
		requestID := uuid.New()
		answer := s.route.put(t, "/v1/account-erasures/"+requestID.String(), "", fiber.MIMEApplicationJSON, erasureCommandBody(requestID, erasureSubject), nil)
		if answer.status != fiber.StatusUnauthorized {
			t.Fatalf("no token = %d", answer.status)
		}
	}
	if answer := s.erase(t); answer.status != fiber.StatusOK {
		t.Fatalf("after refused calls = %d %s", answer.status, answer.body)
	}
}
