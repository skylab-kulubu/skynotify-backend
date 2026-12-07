package middlewares

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/rs/zerolog"
	"github.com/skylab-kulubu/skynotify-backend/internal/oidc/oidctest"
)

const (
	audienceTestSubject = "22222222-2222-4222-8222-222222222222"
	audienceTestEmail   = "ada@yildizskylab.com"
)

// audienceApp is /v1's authentication in mode, with its log written to logs,
// taking the tokens realm signs.
func audienceApp(t *testing.T, realm *oidctest.Realm, mode AudienceMode) (*fiber.App, *int, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	logger := zerolog.New(&logs).Level(zerolog.DebugLevel)
	reached := 0
	app := fiber.New(fiber.Config{ErrorHandler: testErrorHandler})
	app.Use(newAuthMiddleware("skynotify", realm.URL, mode, &logger).Authenticate)
	app.Get("/probe", func(c fiber.Ctx) error {
		reached++
		return c.SendStatus(fiber.StatusNoContent)
	})
	return app, &reached, &logs
}

// formsToken is Forms' service account's token with skynotify:access, aud
// as given (nil: none).
func formsToken(t *testing.T, realm *oidctest.Realm, aud any) string {
	t.Helper()
	claims := map[string]any{
		"sub": audienceTestSubject, "azp": "forms", "client_id": "forms", "preferred_username": "ada.yilmaz",
		"email": audienceTestEmail, "email_verified": true,
		"resource_access": map[string]any{"skynotify": map[string]any{"roles": []any{"skynotify:access"}}},
	}
	if aud != nil {
		claims["aud"] = aud
	}
	return realm.Token(t, claims)
}

func audienceLines(logs *bytes.Buffer) []map[string]any {
	var lines []map[string]any
	for _, raw := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var line map[string]any
		if json.Unmarshal([]byte(raw), &line) == nil && line["event"] == AudienceMissingEvent {
			lines = append(lines, line)
		}
	}
	return lines
}

func TestAudienceModeFromEnv(t *testing.T) {
	t.Parallel()

	for raw, want := range map[string]AudienceMode{
		"":           AudienceOff,
		"  ":         AudienceOff,
		"off":        AudienceOff,
		" log ":      AudienceLog,
		"enforce":    AudienceEnforce,
		"\tenforce ": AudienceEnforce,
	} {
		got, err := AudienceModeFromEnv(func(key string) string {
			if key != "V1_TOKEN_AUDIENCE_MODE" {
				t.Fatalf("read %s", key)
			}
			return raw
		})
		if err != nil || got != want {
			t.Fatalf("%q: mode = %q, err = %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{"on", "true", "LOG", "enforced", "log,enforce"} {
		if _, err := AudienceModeFromEnv(func(string) string { return raw }); err == nil ||
			!strings.Contains(err.Error(), "V1_TOKEN_AUDIENCE_MODE") {
			t.Fatalf("%q: err = %v, want one naming V1_TOKEN_AUDIENCE_MODE", raw, err)
		}
	}
}

// off is SkyNotify before this check: aud is not read, nothing is written.
func TestAudienceOffAcceptsAndWritesNothing(t *testing.T) {
	t.Parallel()

	realm := oidctest.NewRealm(t, "e-skylab")
	for name, token := range map[string]string{
		"no aud":        formsToken(t, realm, nil),
		"other aud":     formsToken(t, realm, []string{"core", "account"}),
		"skynotify aud": formsToken(t, realm, "skynotify"),
	} {
		t.Run(name, func(t *testing.T) {
			app, reached, logs := audienceApp(t, realm, AudienceOff)

			if response := requestWithToken(t, app, token); response.StatusCode != fiber.StatusNoContent || *reached != 1 {
				t.Fatalf("status = %d, handler = %d; want 204, 1", response.StatusCode, *reached)
			}
			if logs.Len() != 0 {
				t.Fatalf("off wrote %s", logs.String())
			}
		})
	}
}

// log accepts every token the token check accepts, and writes one line per accepted
// request whose aud does not name SkyNotify: the caller's client and the mode,
// nothing that identifies a person or carries the token.
func TestAudienceLogAcceptsAndCountsTheMissingAudience(t *testing.T) {
	t.Parallel()

	realm := oidctest.NewRealm(t, "e-skylab")
	noAzp := realm.Token(t, map[string]any{"sub": audienceTestSubject, "aud": "account",
		"resource_access": map[string]any{"skynotify": map[string]any{"roles": []any{"skynotify:access"}}}})
	for name, tc := range map[string]struct {
		token  string
		logged bool
		azp    string
	}{
		"no aud":                  {formsToken(t, realm, nil), true, "forms"},
		"other aud":               {formsToken(t, realm, []string{"core", "account"}), true, "forms"},
		"aud string, not ours":    {formsToken(t, realm, "core"), true, "forms"},
		"no azp":                  {noAzp, true, "none"},
		"aud string skynotify":    {formsToken(t, realm, "skynotify"), false, ""},
		"aud array has skynotify": {formsToken(t, realm, []string{"core", "skynotify"}), false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			app, reached, logs := audienceApp(t, realm, AudienceLog)

			if response := requestWithToken(t, app, tc.token); response.StatusCode != fiber.StatusNoContent || *reached != 1 {
				t.Fatalf("status = %d, handler = %d; want 204, 1", response.StatusCode, *reached)
			}
			lines := audienceLines(logs)
			if !tc.logged {
				if logs.Len() != 0 {
					t.Fatalf("aud names skynotify, yet wrote %s", logs.String())
				}
				return
			}
			if len(lines) != 1 {
				t.Fatalf("want one %s line, got %s", AudienceMissingEvent, logs.String())
			}
			if lines[0]["azp"] != tc.azp || lines[0]["mode"] != "log" {
				t.Fatalf("line = %v, want azp %q mode log", lines[0], tc.azp)
			}
			for _, secret := range []string{tc.token, audienceTestSubject, audienceTestEmail, "ada.yilmaz", "Bearer"} {
				if strings.Contains(logs.String(), secret) {
					t.Fatalf("log carries %q: %s", secret, logs.String())
				}
			}
			for key := range lines[0] {
				switch key {
				case "level", "component", "event", "azp", "mode", "message":
				default:
					t.Fatalf("log line has field %q: %v", key, lines[0])
				}
			}
		})
	}
}

// A request the token check or the role check refuses was never accepted, so
// log mode does not count it.
func TestAudienceLogCountsOnlyAcceptedRequests(t *testing.T) {
	t.Parallel()

	realm := oidctest.NewRealm(t, "e-skylab")
	for name, tc := range map[string]struct {
		token  string
		status int
	}{
		"no SkyNotify role": {realm.Token(t, map[string]any{"sub": audienceTestSubject, "azp": "core", "aud": "core",
			"resource_access": map[string]any{"core": map[string]any{"roles": []any{"x"}}}}), fiber.StatusForbidden},
		"not a JWT": {"opaque.token.value", fiber.StatusUnauthorized},
		"forged": {realm.Forged(t, map[string]any{"sub": audienceTestSubject, "azp": "core", "aud": "core",
			"resource_access": map[string]any{"skynotify": map[string]any{"roles": []any{"skynotify:access"}}}}), fiber.StatusUnauthorized},
	} {
		t.Run(name, func(t *testing.T) {
			app, reached, logs := audienceApp(t, realm, AudienceLog)

			if response := requestWithToken(t, app, tc.token); response.StatusCode != tc.status || *reached != 0 {
				t.Fatalf("status = %d, handler = %d; want %d, 0", response.StatusCode, *reached, tc.status)
			}
			if len(audienceLines(logs)) != 0 {
				t.Fatalf("a refused request was counted: %s", logs.String())
			}
		})
	}
}

// enforce is RFC 9068 §4: a token whose aud does not name SkyNotify was not
// issued for SkyNotify, and gets 401 before any handler runs.
func TestAudienceEnforceRefusesTheMissingAudience(t *testing.T) {
	t.Parallel()

	realm := oidctest.NewRealm(t, "e-skylab")
	for name, tc := range map[string]struct {
		token  string
		status int
		azp    string
	}{
		"no aud":                  {formsToken(t, realm, nil), fiber.StatusUnauthorized, "forms"},
		"other aud":               {formsToken(t, realm, []string{"core", "account"}), fiber.StatusUnauthorized, "forms"},
		"aud string skynotify":    {formsToken(t, realm, "skynotify"), fiber.StatusNoContent, ""},
		"aud array has skynotify": {formsToken(t, realm, []string{"core", "skynotify"}), fiber.StatusNoContent, ""},
	} {
		t.Run(name, func(t *testing.T) {
			app, reached, logs := audienceApp(t, realm, AudienceEnforce)

			response := requestWithToken(t, app, tc.token)
			if response.StatusCode != tc.status {
				t.Fatalf("status = %d, want %d", response.StatusCode, tc.status)
			}
			if tc.status == fiber.StatusNoContent {
				if *reached != 1 || logs.Len() != 0 {
					t.Fatalf("handler = %d, log = %s; want 1 and none", *reached, logs.String())
				}
				return
			}
			if *reached != 0 {
				t.Fatalf("handler ran %d times, want 0", *reached)
			}
			if got := response.Header.Get(fiber.HeaderWWWAuthenticate); got != `Bearer error="invalid_token"` {
				t.Fatalf("WWW-Authenticate = %q", got)
			}
			lines := audienceLines(logs)
			if len(lines) != 1 || lines[0]["azp"] != tc.azp || lines[0]["mode"] != "enforce" {
				t.Fatalf("want one enforce line for %q, got %s", tc.azp, logs.String())
			}
			if strings.Contains(logs.String(), tc.token) || strings.Contains(logs.String(), audienceTestSubject) {
				t.Fatalf("log carries the token or the subject: %s", logs.String())
			}
		})
	}
}

// A token without SkyNotify's roles and without its audience is refused as not
// SkyNotify's (401), not as lacking a role (403).
func TestAudienceEnforceComesBeforeTheRoleCheck(t *testing.T) {
	t.Parallel()

	realm := oidctest.NewRealm(t, "e-skylab")
	app, _, _ := audienceApp(t, realm, AudienceEnforce)

	if response := requestWithToken(t, app, realm.Token(t, map[string]any{"sub": audienceTestSubject, "azp": "core", "aud": "core"})); response.StatusCode != fiber.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", response.StatusCode)
	}
}

// The audience is the client SkyNotify's roles are on (KEYCLOAK_CLIENT_ID), the
// same one the erase route asks for.
func TestAudienceIsTheConfiguredClient(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	logger := zerolog.New(&logs)
	realm := oidctest.NewRealm(t, "e-skylab")
	app := fiber.New(fiber.Config{ErrorHandler: testErrorHandler})
	app.Use(newAuthMiddleware("skynotify-dev", realm.URL, AudienceEnforce, &logger).Authenticate)
	app.Get("/probe", func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusNoContent) })
	token := func(aud string) string {
		return realm.Token(t, map[string]any{"sub": audienceTestSubject, "azp": "x", "aud": aud,
			"resource_access": map[string]any{"skynotify-dev": map[string]any{"roles": []any{"skynotify:access"}}}})
	}

	if response := requestWithToken(t, app, token("skynotify-dev")); response.StatusCode != fiber.StatusNoContent {
		t.Fatalf("aud skynotify-dev: status = %d, want 204", response.StatusCode)
	}
	if response := requestWithToken(t, app, token("skynotify")); response.StatusCode != fiber.StatusUnauthorized {
		t.Fatalf("aud skynotify: status = %d, want 401", response.StatusCode)
	}
}
