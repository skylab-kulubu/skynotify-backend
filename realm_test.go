package main

import (
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/oidc/oidctest"
)

// testRealm stands in for Keycloak's realm in this package's tests: /v1
// verifies the tokens it signs locally, against its published keys, as it
// does the real realm's (internal/oidc).
var testRealm = oidctest.StartRealm("skylab")

// realmToken is an access token testRealm signed. The fixtures' shorthand
// becomes the claims Keycloak writes: test_roles the roles on SkyNotify's
// client (resource_access.skynotify.roles), test_email a verified email,
// test_name the name, and test_userinfo's claims (what userinfo once added)
// the token's own, unless the token already carries them.
func realmToken(t *testing.T, claims map[string]any) string {
	t.Helper()
	all := map[string]any{}
	extra := map[string]any{}
	for name, value := range claims {
		switch name {
		case "test_roles":
			var roles []any
			switch v := value.(type) {
			case []string:
				for _, role := range v {
					roles = append(roles, role)
				}
			case []any:
				roles = v
			}
			all["resource_access"] = map[string]any{"skynotify": map[string]any{"roles": roles}}
		case "test_email":
			if email, _ := value.(string); email != "" {
				all["email"], all["email_verified"] = email, true
			}
		case "test_name":
			if name, _ := value.(string); name != "" {
				all["name"] = name
			}
		case "test_userinfo":
			if userinfo, ok := value.(map[string]any); ok {
				for k, v := range userinfo {
					extra[k] = v
				}
			}
		default:
			all[name] = value
		}
	}
	for k, v := range extra {
		if _, ok := all[k]; !ok {
			all[k] = v
		}
	}
	return testRealm.Token(t, all)
}
