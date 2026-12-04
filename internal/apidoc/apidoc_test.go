package apidoc

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// docs/openapi.json is what make docs builds from the committed swag output
// and public documents: a hand edit, or a swag run without the merge, fails.
func TestCommittedDocumentIsBuilt(t *testing.T) {
	built, err := BuildDir("../../docs")
	if err != nil {
		t.Fatal(err)
	}
	committed, err := os.ReadFile("../../docs/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(built, committed) {
		t.Fatal("docs/openapi.json is not what make docs builds; run make docs")
	}
}

const swagFixture = `{
  "openapi": "3.1.0",
  "servers": [{"url": "api.example.test/api/skynotify/v1"}],
  "tags": [{"name": "Service"}],
  "paths": {
    "/account-erasures/{id}": {"put": {"operationId": "eraseAccount", "responses": {"204": {"description": "ok"}, "x-badges": [{"name": "Uygulama izni (yalnız servis hesabı)"}]}}}
  },
  "components": {
    "schemas": {"Problem": {"type": "object"}},
    "securitySchemes": {
      "keycloak": {"type": "oauth2", "flows": {"authorizationCode": {"authorizationUrl": "https://e.yildizskylab.com/realms/e-skylab/protocol/openid-connect/auth", "tokenUrl": "https://e.yildizskylab.com/realms/e-skylab/protocol/openid-connect/token"}}},
      "keycloakApp": {"type": "oauth2", "flows": {"clientCredentials": {"tokenUrl": "https://e.yildizskylab.com/realms/e-skylab/protocol/openid-connect/token", "scopes": {"a:b": "\t\tRol"}}}}
    }
  }
}`

const publicFixture = `
openapi: 3.1.0
servers:
  - url: /api/skynotify
tags:
  - name: Durum
paths:
  /health:
    get:
      operationId: getHealth
      tags: [Durum]
      security: []
      responses:
        '204':
          description: ok
components:
  schemas:
    Form:
      type: object
`

func build(t *testing.T, public ...string) map[string]any {
	t.Helper()
	raw := make([][]byte, len(public))
	for i, p := range public {
		raw[i] = []byte(p)
	}
	out, err := Build([]byte(swagFixture), raw...)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestBuildMakesServersRelativeAndLiftsExtensions(t *testing.T) {
	doc := build(t)
	servers, _ := json.Marshal(doc["servers"])
	if string(servers) != `[{"url":"/api/skynotify/v1"}]` {
		t.Errorf("servers = %s", servers)
	}
	op := doc["paths"].(map[string]any)["/account-erasures/{id}"].(map[string]any)["put"].(map[string]any)
	if op["x-badges"] == nil || op["responses"].(map[string]any)["x-badges"] != nil {
		t.Errorf("x-badges not on the operation: %v", op)
	}
	schemes := doc["components"].(map[string]any)["securitySchemes"].(map[string]any)
	code := schemes["keycloak"].(map[string]any)["flows"].(map[string]any)["authorizationCode"].(map[string]any)
	if _, ok := code["scopes"].(map[string]any); !ok {
		t.Errorf("authorizationCode has no scopes: %v", code)
	}
	app := schemes["keycloakApp"].(map[string]any)["flows"].(map[string]any)["clientCredentials"].(map[string]any)
	if app["scopes"].(map[string]any)["a:b"] != "Rol" {
		t.Errorf("scope description not trimmed: %v", app["scopes"])
	}
}

func TestBuildMergesPublicDocumentsWithTheirOwnServers(t *testing.T) {
	doc := build(t, publicFixture)
	health := doc["paths"].(map[string]any)["/health"].(map[string]any)
	servers, _ := json.Marshal(health["servers"])
	if string(servers) != `[{"url":"/api/skynotify"}]` {
		t.Errorf("/health servers = %s", servers)
	}
	if doc["components"].(map[string]any)["schemas"].(map[string]any)["Form"] == nil {
		t.Error("public schema not merged")
	}
	tags, _ := json.Marshal(doc["tags"])
	if !strings.Contains(string(tags), `"Durum"`) || !strings.Contains(string(tags), `"Service"`) {
		t.Errorf("tags = %s", tags)
	}
}

func TestBuildRefusesAPathOrSchemaInTwoDocuments(t *testing.T) {
	if _, err := Build([]byte(swagFixture), []byte(publicFixture), []byte(publicFixture)); err == nil {
		t.Fatal("the same path in two documents was accepted")
	}
	clash := strings.Replace(publicFixture, "Form:", "Problem:", 1)
	clash = strings.Replace(clash, "/health", "/other", 1)
	if _, err := Build([]byte(swagFixture), []byte(clash)); err == nil {
		t.Fatal("the same schema in two documents was accepted")
	}
}

func TestForRealmPutsTheDeploymentsRealmInTheOAuthAddresses(t *testing.T) {
	doc := []byte(`{"tokenUrl": "https://e.yildizskylab.com/realms/e-skylab/protocol/openid-connect/token", "x": "https://e.yildizskylab.com/realms/e-skylab-other"}`)
	got := ForRealm(doc, "https://e.yildizskylab.com/realms/e-skylab-sandbox/")
	want := `{"tokenUrl": "https://e.yildizskylab.com/realms/e-skylab-sandbox/protocol/openid-connect/token", "x": "https://e.yildizskylab.com/realms/e-skylab-other"}`
	if got != want {
		t.Errorf("ForRealm = %s", got)
	}
	if ForRealm(doc, "") != string(doc) {
		t.Error("an empty realm changed the document")
	}
}
