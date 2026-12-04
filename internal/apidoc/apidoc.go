// Package apidoc builds the OpenAPI document SkyNotify serves at
// /docs/openapi.json (ADR-0102): swag's output for the /v1 routes merged with
// the hand-written documents of the routes outside /v1 (docs/*-public.openapi.yaml),
// written to docs/openapi.json by `make docs`. CI regenerates it and fails on
// a difference (e-skylab's openapi-gate).
package apidoc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"sigs.k8s.io/yaml"
)

const (
	// Server is where the /v1 routes are, relative to the host the document
	// was read from: production and sandbox serve the same document.
	Server = "/api/skynotify/v1"
	// AnnotatedRealm is the realm main.go's annotations name in the OAuth
	// addresses; ForRealm puts this deployment's realm in its place.
	AnnotatedRealm = "https://e.yildizskylab.com/realms/e-skylab"
)

var methods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}

// Build merges swag's OpenAPI 3.1 JSON with the hand-written public documents
// (YAML or JSON). A public document's paths keep its own (relative) servers as
// path-level servers, since they are outside /v1. A path or schema both define
// is an error. The output is indented JSON with sorted keys.
func Build(swag []byte, public ...[]byte) ([]byte, error) {
	var doc map[string]any
	if err := json.Unmarshal(swag, &doc); err != nil {
		return nil, fmt.Errorf("swag document: %w", err)
	}
	doc["servers"] = []any{map[string]any{"url": Server}}
	paths := object(doc, "paths")
	for _, item := range paths {
		liftOperationExtensions(item)
	}
	fixSecuritySchemes(doc)

	for i, raw := range public {
		js, err := yaml.YAMLToJSON(raw)
		if err != nil {
			return nil, fmt.Errorf("public document %d: %w", i, err)
		}
		var pub map[string]any
		if err := json.Unmarshal(js, &pub); err != nil {
			return nil, fmt.Errorf("public document %d: %w", i, err)
		}
		servers, ok := pub["servers"].([]any)
		if !ok || len(servers) == 0 {
			return nil, fmt.Errorf("public document %d has no servers", i)
		}
		for path, item := range object(pub, "paths") {
			if _, taken := paths[path]; taken {
				return nil, fmt.Errorf("path %s is in two documents", path)
			}
			m, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("path %s is not an object", path)
			}
			m["servers"] = servers
			paths[path] = m
		}
		schemas := object(object(doc, "components"), "schemas")
		for name, schema := range object(object(pub, "components"), "schemas") {
			if _, taken := schemas[name]; taken {
				return nil, fmt.Errorf("schema %s is in two documents", name)
			}
			schemas[name] = schema
		}
		mergeTags(doc, pub)
	}

	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "    ")
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// ForRealm puts this deployment's realm (KEYCLOAK_REALM_URL, the issuer the
// service already checks tokens against) in the document's OAuth addresses.
// An empty realm leaves the document as built.
func ForRealm(document []byte, realm string) string {
	realm = strings.TrimRight(realm, "/")
	if realm == "" || realm == AnnotatedRealm {
		return string(document)
	}
	return strings.ReplaceAll(string(document), `"`+AnnotatedRealm+`/`, `"`+realm+`/`)
}

// liftOperationExtensions moves x- extensions swag v2 (rc5) writes under an
// operation's responses to the operation itself, where OpenAPI readers (the
// API reference's x-badges) look for them.
func liftOperationExtensions(item any) {
	m, ok := item.(map[string]any)
	if !ok {
		return
	}
	for _, method := range methods {
		op, ok := m[method].(map[string]any)
		if !ok {
			continue
		}
		responses, ok := op["responses"].(map[string]any)
		if !ok {
			continue
		}
		for key, value := range responses {
			if strings.HasPrefix(key, "x-") {
				op[key] = value
				delete(responses, key)
			}
		}
	}
}

// fixSecuritySchemes gives every OAuth flow its required scopes map (swag
// leaves it out when there is none) and trims the scope descriptions of the
// alignment swag fmt puts in the annotations.
func fixSecuritySchemes(doc map[string]any) {
	for _, scheme := range object(object(doc, "components"), "securitySchemes") {
		flows, _ := scheme.(map[string]any)["flows"].(map[string]any)
		for _, flow := range flows {
			f, ok := flow.(map[string]any)
			if !ok {
				continue
			}
			scopes, ok := f["scopes"].(map[string]any)
			if !ok {
				scopes = map[string]any{}
				f["scopes"] = scopes
			}
			for name, description := range scopes {
				if s, ok := description.(string); ok {
					scopes[name] = strings.TrimSpace(s)
				}
			}
		}
	}
}

func mergeTags(doc, pub map[string]any) {
	tags, _ := doc["tags"].([]any)
	have := map[string]bool{}
	for _, t := range tags {
		if m, ok := t.(map[string]any); ok {
			have[fmt.Sprint(m["name"])] = true
		}
	}
	added, _ := pub["tags"].([]any)
	for _, t := range added {
		if m, ok := t.(map[string]any); ok && !have[fmt.Sprint(m["name"])] {
			tags = append(tags, m)
			have[fmt.Sprint(m["name"])] = true
		}
	}
	doc["tags"] = tags
}

// object returns parent[key] as an object, creating it when missing.
func object(parent map[string]any, key string) map[string]any {
	if m, ok := parent[key].(map[string]any); ok {
		return m
	}
	m := map[string]any{}
	parent[key] = m
	return m
}

// PublicDocuments is the glob, inside the docs directory, of the hand-written
// documents Build merges.
const PublicDocuments = "*-public.openapi.yaml"

// BuildDir builds the document from a docs directory: swagger.json and every
// PublicDocuments file, in name order.
func BuildDir(dir string) ([]byte, error) {
	swag, err := os.ReadFile(filepath.Join(dir, "swagger.json"))
	if err != nil {
		return nil, err
	}
	names, err := filepath.Glob(filepath.Join(dir, PublicDocuments))
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	public := make([][]byte, 0, len(names))
	for _, name := range names {
		raw, err := os.ReadFile(name)
		if err != nil {
			return nil, err
		}
		public = append(public, raw)
	}
	return Build(swag, public...)
}
