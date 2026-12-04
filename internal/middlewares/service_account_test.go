package middlewares

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/oidc/oidctest"
)

// A service account's token (client_id = azp) passes; a person's token,
// whatever its roles, does not.
func TestRequireServiceAccountRefusesAPersonsToken(t *testing.T) {
	sub := uuid.NewString()
	realm := oidctest.NewRealm(t, "e-skylab")
	for _, mutation := range []string{"none", "person", "client id of another client", "client id without azp"} {
		t.Run(mutation, func(t *testing.T) {
			claims := map[string]any{"sub": sub, "azp": "core", "client_id": "core", "aud": []string{"skynotify"},
				"resource_access": map[string]any{"skynotify": map[string]any{"roles": []any{"skynotify:notifications:send"}}}}
			switch mutation {
			case "person":
				claims["azp"] = "account-center"
				delete(claims, "client_id")
			case "client id of another client":
				claims["client_id"] = "forms"
			case "client id without azp":
				delete(claims, "azp")
			}
			app := fiber.New(fiber.Config{ErrorHandler: testErrorHandler})
			app.Use(NewAuthMiddleware("skynotify", realm.URL, AudienceOff).Authenticate)
			app.Post("/notifications", RequireServiceAccount(), func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusNoContent) })
			req := httptest.NewRequest(http.MethodPost, "/notifications", nil)
			req.Header.Set("Authorization", "Bearer "+realm.Token(t, claims))
			resp, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if mutation == "none" {
				if resp.StatusCode != fiber.StatusNoContent {
					t.Fatalf("service account: status=%d, want 204", resp.StatusCode)
				}
				return
			}
			var body struct {
				Code string `json:"code"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&body)
			if resp.StatusCode != fiber.StatusForbidden || body.Code != "auth.service_account_required" {
				t.Fatalf("status=%d code=%q, want 403 auth.service_account_required", resp.StatusCode, body.Code)
			}
		})
	}
}
