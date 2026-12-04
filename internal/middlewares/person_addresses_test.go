package middlewares

import (
	"reflect"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/internal/oidc/oidctest"
)

// A person's own routes know the person's own addresses (GET
// /v1/me/email-delivery; hub ticket rabbitmq-olaylar 10): the token's email,
// only when the token says Keycloak has verified it, and its school address
// (school_email). Trimmed and lower-cased, each once; nothing else.
func TestAuthenticatePersonKeepsThePersonsOwnAddresses(t *testing.T) {
	t.Parallel()

	realm := oidctest.NewRealm(t, "e-skylab")
	for name, tc := range map[string]struct {
		claims map[string]any
		want   []string
	}{
		"verified email":         {map[string]any{"email": " Ada@YildizSkyLab.com ", "email_verified": true}, []string{"ada@yildizskylab.com"}},
		"email, verified unsaid": {map[string]any{"email": "ada@yildizskylab.com"}, nil},
		"unverified email":       {map[string]any{"email": "ada@yildizskylab.com", "email_verified": false}, nil},
		"blank email":            {map[string]any{"email": "  ", "email_verified": true}, nil},
		"no address":             {nil, nil},
		"school": {map[string]any{"email": "ada@example.com", "email_verified": true, "school_email": " Ada.Yilmaz@std.yildiz.edu.tr"},
			[]string{"ada@example.com", "ada.yilmaz@std.yildiz.edu.tr"}},
		"school kept when email is unverified": {map[string]any{"email": "ada@example.com", "email_verified": false, "school_email": "ada.yilmaz@std.yildiz.edu.tr"},
			[]string{"ada.yilmaz@std.yildiz.edu.tr"}},
		"the same address once": {map[string]any{"email": "ada.yilmaz@std.yildiz.edu.tr", "email_verified": true, "school_email": "ADA.YILMAZ@std.yildiz.edu.tr"},
			[]string{"ada.yilmaz@std.yildiz.edu.tr"}},
		"a school claim that is not a string": {map[string]any{"email": "ada@example.com", "email_verified": true, "school_email": []string{"x@std.yildiz.edu.tr"}},
			[]string{"ada@example.com"}},
	} {
		t.Run(name, func(t *testing.T) {
			claims := map[string]any{"sub": audienceTestSubject, "azp": "account-center", "aud": []string{"skynotify"}}
			for k, v := range tc.claims {
				claims[k] = v
			}
			var got []string
			reached := false
			app := fiber.New(fiber.Config{ErrorHandler: testErrorHandler})
			app.Use(NewAuthMiddleware("skynotify", realm.URL, AudienceOff).AuthenticatePerson)
			app.Get("/probe", func(c fiber.Ctx) error {
				reached = true
				got = PersonAddresses(c)
				return c.SendStatus(fiber.StatusNoContent)
			})

			if response := requestWithToken(t, app, realm.Token(t, claims)); response.StatusCode != fiber.StatusNoContent || !reached {
				t.Fatalf("status = %d, want 204", response.StatusCode)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("addresses = %#v, want %#v", got, tc.want)
			}
		})
	}
}

// A person's route takes only a person's own token issued for SkyNotify: aud
// without SkyNotify is 401, a service account's token 403, a token the realm
// did not issue 401.
func TestAuthenticatePersonRefuses(t *testing.T) {
	t.Parallel()

	realm := oidctest.NewRealm(t, "e-skylab")
	person := map[string]any{"sub": audienceTestSubject, "azp": "skyapp", "aud": []string{"skynotify"}}
	with := func(name string, value any) map[string]any {
		claims := map[string]any{}
		for k, v := range person {
			claims[k] = v
		}
		claims[name] = value
		return claims
	}
	for name, tc := range map[string]struct {
		token string
		want  int
	}{
		"a person's":          {realm.Token(t, person), fiber.StatusNoContent},
		"another audience":    {realm.Token(t, with("aud", []string{"core"})), fiber.StatusUnauthorized},
		"a service account's": {realm.Token(t, with("client_id", "skyapp")), fiber.StatusForbidden},
		"forged":              {realm.Forged(t, person), fiber.StatusUnauthorized},
		"no token":            {"", fiber.StatusUnauthorized},
	} {
		t.Run(name, func(t *testing.T) {
			app := fiber.New(fiber.Config{ErrorHandler: testErrorHandler})
			app.Use(NewAuthMiddleware("skynotify", realm.URL, AudienceOff).AuthenticatePerson)
			app.Get("/probe", func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusNoContent) })
			if response := requestWithToken(t, app, tc.token); response.StatusCode != tc.want {
				t.Fatalf("status = %d, want %d", response.StatusCode, tc.want)
			}
		})
	}
}

// A route that did not run AuthenticatePerson has no addresses.
func TestPersonAddressesWithoutThePersonCheckAreNone(t *testing.T) {
	t.Parallel()
	app := fiber.New(fiber.Config{ErrorHandler: testErrorHandler})
	var got []string
	app.Get("/probe", func(c fiber.Ctx) error {
		c.Locals(personAddressesKey, "not a list")
		got = PersonAddresses(c)
		return c.SendStatus(fiber.StatusNoContent)
	})
	if response := requestWithToken(t, app, ""); response.StatusCode != fiber.StatusNoContent || got != nil {
		t.Fatalf("status %d addresses %#v", response.StatusCode, got)
	}
}
