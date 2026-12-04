package middlewares

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/oidc/oidctest"
)

func TestFormsSourceConfigIsDisabledUntilIdentityAndLimitAreConfigured(t *testing.T) {
	for _, values := range []map[string]string{{}, {"SKYNOTIFY_FORMS_SOURCE_SERVICE_SUB": uuid.NewString()}, {"SKYNOTIFY_FORMS_SOURCE_MAX_RECIPIENTS": "101"}} {
		cfg, err := FormsSourceConfigFromEnv(func(k string) string { return values[k] }, "realm", "skynotify")
		if err != nil || cfg.Enabled() {
			t.Fatalf("incomplete config enabled source creation: enabled=%v error=%v", cfg.Enabled(), err)
		}
	}
	for _, value := range []string{"0", "-1", "many"} {
		_, err := FormsSourceConfigFromEnv(func(k string) string {
			if k == "SKYNOTIFY_FORMS_SOURCE_MAX_RECIPIENTS" {
				return value
			}
			return ""
		}, "realm", "skynotify")
		if err == nil {
			t.Fatal("invalid configured limit accepted")
		}
	}
}

func TestFormsSourceIdentityRequiresTheAcceptedServiceSubjectAndAllClaims(t *testing.T) {
	service := uuid.NewString()
	realm := oidctest.NewRealm(t, "e-skylab")
	for _, mutation := range []string{"none", "public client", "human subject", "another subject", "wrong issuer", "wrong audience", "missing client id", "disabled"} {
		t.Run(mutation, func(t *testing.T) {
			claims := map[string]any{"sub": service, "azp": "forms", "client_id": "forms", "aud": []string{"skynotify"},
				"resource_access": map[string]any{"skynotify": map[string]any{"roles": []any{"skynotify:access", "skynotify:mails:send"}}}}
			cfg := FormsSourceConfig{ServiceSub: service, ClientID: "forms", Issuer: realm.URL, Audience: "skynotify", MaxRecipients: 101}
			want := fiber.StatusForbidden
			switch mutation {
			case "none":
				want = fiber.StatusNoContent
			case "public client":
				claims["azp"] = "skyforms"
				claims["client_id"] = "skyforms"
			case "human subject":
				cfg.ServiceSub = uuid.NewString()
			case "another subject":
				claims["sub"] = uuid.NewString()
			case "wrong issuer":
				// A token of another realm is not verified at all.
				claims["iss"] = "other realm"
				want = fiber.StatusUnauthorized
			case "wrong audience":
				claims["aud"] = []string{"forms"}
			case "missing client id":
				delete(claims, "client_id")
			case "disabled":
				cfg.ServiceSub = ""
				want = fiber.StatusServiceUnavailable
			}
			app := fiber.New(fiber.Config{ErrorHandler: testErrorHandler})
			app.Use(NewAuthMiddleware("skynotify", realm.URL, AudienceOff).Authenticate)
			app.Post("/source", RequireFormsSourceService(cfg), func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusNoContent) })
			req := httptest.NewRequest(http.MethodPost, "/source", nil)
			req.Header.Set("Authorization", "Bearer "+realm.Token(t, claims))
			resp, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != want {
				t.Fatalf("status=%d, want %d", resp.StatusCode, want)
			}
		})
	}
}
