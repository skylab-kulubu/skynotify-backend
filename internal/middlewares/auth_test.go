package middlewares

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/internal/oidc/oidctest"
)

const authTestSubject = "11111111-1111-4111-8111-111111111111"

// newRealm stands in for the Keycloak realm: /v1 reads its keys at
// <realm.URL>/protocol/openid-connect/certs and takes the tokens it signs.
func newRealm(t *testing.T) *oidctest.Realm {
	t.Helper()
	return oidctest.NewRealm(t, "e-skylab")
}

// accessClaims is a token's claims for SkyNotify's /v1: authTestSubject with
// skynotify:access, and extra on top.
func accessClaims(extra map[string]any) map[string]any {
	claims := map[string]any{
		"sub": authTestSubject, "azp": "skynotify", "aud": []any{"skynotify"},
		"resource_access": map[string]any{"skynotify": map[string]any{"roles": []any{"skynotify:access"}}},
	}
	for k, v := range extra {
		claims[k] = v
	}
	return claims
}

func authApp(realmURL string) (*fiber.App, *int) {
	reached := 0
	app := fiber.New(fiber.Config{ErrorHandler: testErrorHandler})
	app.Use(NewAuthMiddleware("skynotify", realmURL, AudienceOff).Authenticate)
	app.Get("/probe", func(c fiber.Ctx) error {
		reached++
		return c.SendStatus(fiber.StatusNoContent)
	})
	return app, &reached
}

func requestWithToken(t *testing.T, app *fiber.App, token string) *http.Response {
	t.Helper()
	request := httptest.NewRequest(fiber.MethodGet, "/probe", nil)
	if token != "" {
		request.Header.Set(fiber.HeaderAuthorization, "Bearer "+token)
	}
	response, err := app.Test(request, fiber.TestConfig{Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return response
}

// An expired token is the caller's ended session: 401, never a 500 the
// operator reads as a broken server.
func TestExpiredTokenIsUnauthorizedNotInternalError(t *testing.T) {
	t.Parallel()

	realm := newRealm(t)
	app, reached := authApp(realm.URL)

	response := requestWithToken(t, app, realm.Token(t, accessClaims(map[string]any{"exp": time.Now().Add(-time.Second).Unix()})))

	if response.StatusCode != fiber.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", response.StatusCode)
	}
	if got := response.Header.Get(fiber.HeaderWWWAuthenticate); got != `Bearer error="invalid_token"` {
		t.Fatalf("WWW-Authenticate = %q", got)
	}
	if *reached != 0 {
		t.Fatalf("handler ran %d times, want 0", *reached)
	}
}

// What the realm did not issue, or no longer stands behind, is 401.
func TestRejectedTokenIsUnauthorized(t *testing.T) {
	t.Parallel()

	realm := newRealm(t)
	sandbox := oidctest.NewRealm(t, "e-skylab-sandbox")
	for name, token := range map[string]string{
		"signed by someone else":   realm.Forged(t, accessClaims(nil)),
		"another realm's":          sandbox.Token(t, accessClaims(nil)),
		"no expiry":                realm.Token(t, accessClaims(map[string]any{"exp": oidctest.Omit})),
		"not yet valid":            realm.Token(t, accessClaims(map[string]any{"nbf": time.Now().Add(time.Minute).Unix()})),
		"an ID token":              realm.Token(t, accessClaims(map[string]any{"typ": "ID"})),
		"a subject not Keycloak's": realm.Token(t, accessClaims(map[string]any{"sub": "ada"})),
		"no subject":               realm.Token(t, accessClaims(map[string]any{"sub": oidctest.Omit})),
		"not a JWT":                "opaque.token.value",
	} {
		t.Run(name, func(t *testing.T) {
			app, reached := authApp(realm.URL)

			if response := requestWithToken(t, app, token); response.StatusCode != fiber.StatusUnauthorized || *reached != 0 {
				t.Fatalf("status = %d, handler = %d; want 401, 0", response.StatusCode, *reached)
			}
		})
	}
}

// Keycloak's keys not readable, before any was held, is not the caller's
// fault: 503, not "your token is bad".
func TestIdentityProviderFailureIsServiceUnavailable(t *testing.T) {
	t.Parallel()

	down := newRealm(t)
	down.SetDown(true)
	closed := newRealm(t)
	closed.Close()
	for name, tc := range map[string]struct {
		realm *oidctest.Realm
	}{
		"keycloak 503": {down},
		"unreachable":  {closed},
	} {
		t.Run(name, func(t *testing.T) {
			app, reached := authApp(tc.realm.URL)

			response := requestWithToken(t, app, tc.realm.Token(t, accessClaims(nil)))

			if response.StatusCode != fiber.StatusServiceUnavailable {
				t.Fatalf("status = %d, want 503", response.StatusCode)
			}
			if *reached != 0 {
				t.Fatalf("handler ran %d times, want 0", *reached)
			}
		})
	}
}

// Keycloak down once its keys are held: /v1 asks it nothing per request, so
// tokens it signed still get in and a forged one still does not.
func TestKeycloakDownKeepsTheKeysHeld(t *testing.T) {
	t.Parallel()

	realm := newRealm(t)
	app, reached := authApp(realm.URL)
	if response := requestWithToken(t, app, realm.Token(t, accessClaims(nil))); response.StatusCode != fiber.StatusNoContent {
		t.Fatalf("status = %d, want 204", response.StatusCode)
	}
	realm.Close()
	for i := 0; i < 3; i++ {
		if response := requestWithToken(t, app, realm.Token(t, accessClaims(nil))); response.StatusCode != fiber.StatusNoContent {
			t.Fatalf("with Keycloak down: status = %d, want 204", response.StatusCode)
		}
	}
	if response := requestWithToken(t, app, realm.Forged(t, accessClaims(nil))); response.StatusCode != fiber.StatusUnauthorized {
		t.Fatalf("a forged token with Keycloak down: status = %d, want 401", response.StatusCode)
	}
	if *reached != 4 || realm.Fetches() != 1 {
		t.Fatalf("handler = %d, JWKS fetches = %d; want 4, 1", *reached, realm.Fetches())
	}
}

func TestAcceptedTokenReachesTheHandler(t *testing.T) {
	t.Parallel()

	realm := newRealm(t)
	app, reached := authApp(realm.URL)

	response := requestWithToken(t, app, realm.Token(t, accessClaims(nil)))

	if response.StatusCode != fiber.StatusNoContent {
		t.Fatalf("status = %d, want 204", response.StatusCode)
	}
	if *reached != 1 {
		t.Fatalf("handler ran %d times, want 1", *reached)
	}
}

// The roles are the token's on SkyNotify's client: none there is 403,
// whatever another client or the realm gives.
func TestRolesAreTheTokensOnSkyNotifysClient(t *testing.T) {
	t.Parallel()

	realm := newRealm(t)
	for name, tc := range map[string]struct {
		extra map[string]any
		want  int
	}{
		"skynotify's roles": {nil, fiber.StatusNoContent},
		"none":              {map[string]any{"resource_access": map[string]any{}}, fiber.StatusForbidden},
		"another client's": {map[string]any{"resource_access": map[string]any{"core": map[string]any{"roles": []any{"skynotify:access"}}}},
			fiber.StatusForbidden},
		"the realm's": {map[string]any{"resource_access": oidctest.Omit, "realm_access": map[string]any{"roles": []any{"skynotify:access"}}},
			fiber.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			app, _ := authApp(realm.URL)
			if response := requestWithToken(t, app, realm.Token(t, accessClaims(tc.extra))); response.StatusCode != tc.want {
				t.Fatalf("status = %d, want %d", response.StatusCode, tc.want)
			}
		})
	}
}

func TestMissingOrMalformedAuthorizationHeaderIsForbidden(t *testing.T) {
	t.Parallel()

	realm := newRealm(t)

	app, _ := authApp(realm.URL)
	if response := requestWithToken(t, app, ""); response.StatusCode != fiber.StatusForbidden {
		t.Fatalf("missing header: status = %d, want 403", response.StatusCode)
	}

	app, _ = authApp(realm.URL)
	request := httptest.NewRequest(fiber.MethodGet, "/probe", nil)
	request.Header.Set(fiber.HeaderAuthorization, "Basic aGVsbG8=")
	response, err := app.Test(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != fiber.StatusForbidden {
		t.Fatalf("basic auth: status = %d, want 403", response.StatusCode)
	}
}

// A Mail template version records who wrote it by name, and there is no user
// directory to look a subject up in later, so the name is taken from the token
// at the time: the person's name, or the username when the token carries no
// name — a service account, the Template seed's client, has only that.
func TestAuthenticatedNameIsTheTokensNameOrUsername(t *testing.T) {
	t.Parallel()

	realm := newRealm(t)
	for name, tc := range map[string]struct {
		claims map[string]any
		want   any
	}{
		"person":          {map[string]any{"name": "Ada Yılmaz", "preferred_username": "ada.yilmaz"}, "Ada Yılmaz"},
		"given, family":   {map[string]any{"given_name": "Ada", "family_name": "Yılmaz", "preferred_username": "ada.yilmaz"}, "Ada Yılmaz"},
		"service account": {map[string]any{"preferred_username": "service-account-skynotify-seed"}, "service-account-skynotify-seed"},
		"blank name":      {map[string]any{"name": "  ", "preferred_username": "ada.yilmaz"}, "ada.yilmaz"},
		"neither":         {map[string]any{"email": "ada@yildizskylab.com"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			var got any
			app := fiber.New(fiber.Config{ErrorHandler: testErrorHandler})
			app.Use(NewAuthMiddleware("skynotify", realm.URL, AudienceOff).Authenticate)
			app.Get("/probe", func(c fiber.Ctx) error {
				got = c.Locals("user_name")
				return c.SendStatus(fiber.StatusNoContent)
			})

			if response := requestWithToken(t, app, realm.Token(t, accessClaims(tc.claims))); response.StatusCode != fiber.StatusNoContent {
				t.Fatalf("status = %d, want 204", response.StatusCode)
			}
			if got != tc.want {
				t.Fatalf("user_name = %#v, want %#v", got, tc.want)
			}
		})
	}
}

// A Mail onayı decision is mailed to whoever submitted the request, also when
// SkyNotify itself expires it days later with no token to ask, so the address
// the token carried is kept at submission — only one Keycloak has verified:
// an unverified one is taken as none, and "user_email_unverified" says why.
func TestAuthenticatedEmailIsTheTokensVerifiedEmail(t *testing.T) {
	t.Parallel()

	realm := newRealm(t)
	for name, tc := range map[string]struct {
		claims     map[string]any
		want       any
		unverified any
	}{
		"verified":   {map[string]any{"name": "Ada Yılmaz", "email": "ada@yildizskylab.com", "email_verified": true}, "ada@yildizskylab.com", nil},
		"unverified": {map[string]any{"name": "Ada Yılmaz", "email": "ada@yildizskylab.com", "email_verified": false}, nil, true},
		"unsaid":     {map[string]any{"name": "Ada Yılmaz", "email": "ada@yildizskylab.com"}, nil, true},
		"not a bool": {map[string]any{"name": "Ada Yılmaz", "email": "ada@yildizskylab.com", "email_verified": "true"}, nil, true},
		"blank":      {map[string]any{"name": "Ada Yılmaz", "email": " ", "email_verified": true}, nil, nil},
		"missing":    {map[string]any{"preferred_username": "service-account-skynotify-seed"}, nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			var got, unverified any
			app := fiber.New(fiber.Config{ErrorHandler: testErrorHandler})
			app.Use(NewAuthMiddleware("skynotify", realm.URL, AudienceOff).Authenticate)
			app.Get("/probe", func(c fiber.Ctx) error {
				got = c.Locals("user_email")
				unverified = c.Locals("user_email_unverified")
				return c.SendStatus(fiber.StatusNoContent)
			})

			if response := requestWithToken(t, app, realm.Token(t, accessClaims(tc.claims))); response.StatusCode != fiber.StatusNoContent {
				t.Fatalf("status = %d, want 204", response.StatusCode)
			}
			if got != tc.want || unverified != tc.unverified {
				t.Fatalf("user_email = %#v, user_email_unverified = %#v; want %#v, %#v", got, unverified, tc.want, tc.unverified)
			}
		})
	}
}
