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
  "tags": [{"name": "Servisler arası"}],
  "paths": {
    "/account-erasures/{id}": {"put": {"operationId": "eraseAccount", "responses": {"204": {"description": "ok"}, "403": {"description": "no", "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Problem"}}}}, "x-badges": [{"name": "Uygulama izni (yalnız servis hesabı)"}]}}},
    "/forms": {"get": {"operationId": "listForms", "responses": {"200": {"description": "ok", "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Problem"}}}}, "400": {"description": "no", "content": {"application/json": {"schema": {"type": "string"}}}}}}},
    "/forms.csv": {"get": {"operationId": "downloadForms", "responses": {"200": {"description": "ok", "content": {"text/csv": {"schema": {"type": "file"}}}}, "403": {"description": "no", "content": {"text/csv": {"schema": {"$ref": "#/components/schemas/Problem"}}}}}}}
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
	if !strings.Contains(string(tags), `"Durum"`) || !strings.Contains(string(tags), `"Servisler arası"`) {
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

// An error body that is the Problem schema is application/problem+json, as
// apperrors.WriteProblem sends it; anything else keeps swag's media type.
func TestBuildServesProblemBodiesAsProblemJSON(t *testing.T) {
	doc := build(t)
	paths := doc["paths"].(map[string]any)
	content := func(path, method, status string) string {
		r := paths[path].(map[string]any)[method].(map[string]any)["responses"].(map[string]any)[status].(map[string]any)
		types := []string{}
		for k := range r["content"].(map[string]any) {
			types = append(types, k)
		}
		return strings.Join(types, ",")
	}
	if got := content("/account-erasures/{id}", "put", "403"); got != "application/problem+json" {
		t.Errorf("403 content = %s", got)
	}
	if got := content("/forms", "get", "400"); got != "application/json" {
		t.Errorf("a non-Problem body moved: %s", got)
	}
	if got := content("/forms", "get", "200"); got != "application/problem+json" {
		t.Errorf("200 content = %s (a Problem body is problem+json whatever its status)", got)
	}
	if got := content("/forms.csv", "get", "403"); got != "application/problem+json" {
		t.Errorf("a CSV route's 403 content = %s", got)
	}
	if got := content("/forms.csv", "get", "200"); got != "text/csv" {
		t.Errorf("a CSV file's content = %s", got)
	}
	file, _ := json.Marshal(paths["/forms.csv"].(map[string]any)["get"].(map[string]any)["responses"].(map[string]any)["200"])
	if !strings.Contains(string(file), `"schema":{"type":"string"}`) {
		t.Errorf("a file body is %s, want a string", file)
	}
}

// A property that may be null says so in OpenAPI 3.1's terms, its description
// kept; one not marked stays as it is.
func TestBuildSaysAPropertyMayBeNull(t *testing.T) {
	out, err := Build([]byte(`{"components":{"schemas":{"A":{"properties":{
		"seat":{"$ref":"#/components/schemas/B","description":"Koltuk","x-nullable":true},
		"link":{"type":"string","x-nullable":true},
		"can":{"$ref":"#/components/schemas/B"}}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	properties := object(object(object(object(doc, "components"), "schemas"), "A"), "properties")
	seat, _ := json.Marshal(properties["seat"])
	if string(seat) != `{"anyOf":[{"$ref":"#/components/schemas/B"},{"type":"null"}],"description":"Koltuk"}` {
		t.Errorf("seat = %s", seat)
	}
	if link, _ := json.Marshal(properties["link"]); string(link) != `{"type":["string","null"]}` {
		t.Errorf("link = %s", link)
	}
	if can, _ := json.Marshal(properties["can"]); string(can) != `{"$ref":"#/components/schemas/B"}` {
		t.Errorf("can = %s", can)
	}
}
