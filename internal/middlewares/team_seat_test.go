package middlewares

import (
	"context"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/internal/oidc/oidctest"
	"github.com/skylab-kulubu/skynotify-backend/internal/teams"
)

type fixedLeaders []teams.Team

func (l fixedLeaders) Led(context.Context, string) ([]teams.Team, error) { return l, nil }

const seatSub = "a1a1a1a1-1111-4111-8111-111111111111"

func seatToken(t *testing.T, realm *oidctest.Realm, roles []string) string {
	t.Helper()
	granted := make([]any, len(roles))
	for i, role := range roles {
		granted[i] = role
	}
	return realm.Token(t, map[string]any{"sub": seatSub, "azp": "skynotify-frontend", "aud": []string{"skynotify"},
		"resource_access": map[string]any{"skynotify": map[string]any{"roles": granted}}})
}

// A Leader without skynotify:access whose token carries another SkyNotify role
// (an approver's) goes on with none: on Team mail's routes they are a Leader
// and nothing more. With skynotify:access, the roles stay as they are.
func TestTheSeatWithoutAccessCarriesNoRole(t *testing.T) {
	realm := oidctest.NewRealm(t, "e-skylab")
	for name, tc := range map[string]struct {
		roles []string
		want  []string
		seat  bool
	}{
		"approver without access": {[]string{"skynotify:mails:approve", "skynotify:lists:read"}, []string{}, true},
		"no role":                 {nil, []string{}, true},
		"access":                  {[]string{"skynotify:access", "skynotify:mails:approve"}, []string{"skynotify:access", "skynotify:mails:approve"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			app := fiber.New(fiber.Config{ErrorHandler: testErrorHandler})
			var roles []string
			seat := false
			app.Get("/probe", NewAuthMiddleware("skynotify", realm.URL, AudienceOff).AuthenticateTeamSender,
				RequireAccessOrTeamLeader(fixedLeaders{{Path: "/UYELER/ARGE/WEBLAB"}}),
				func(c fiber.Ctx) error {
					roles, _ = c.Locals("roles").([]string)
					seat = TeamSeat(c)
					return c.SendStatus(fiber.StatusNoContent)
				})
			request := httptest.NewRequest(fiber.MethodGet, "/probe", nil)
			request.Header.Set(fiber.HeaderAuthorization, "Bearer "+seatToken(t, realm, tc.roles))
			response, err := app.Test(request)
			if err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != fiber.StatusNoContent || !slices.Equal(roles, tc.want) || seat != tc.seat {
				t.Fatalf("status %d, roles %v, seat %v; want 204, %v, %v", response.StatusCode, roles, seat, tc.want, tc.seat)
			}
		})
	}
}
