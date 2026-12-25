// Package apidoc builds the OpenAPI document SkyNotify serves at
// /docs/openapi.json (ADR-0102): swag's output for the /v1 routes merged with
// the hand-written documents of the routes outside /v1 (docs/*-public.openapi.yaml),
// written to docs/openapi.json by `make docs`. CI regenerates it and fails on
// a difference (e-skylab's openapi-gate). It runs at build time only: the
// service imports internal/apidoc/realm, which keeps YAML out of its binary.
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

// Server is where the /v1 routes are, relative to the host the document was
// read from: production and sandbox serve the same document.
const Server = "/api/skynotify/v1"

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
		problemContent(item)
	}
	fixSecuritySchemes(doc)
	for _, schema := range object(object(doc, "components"), "schemas") {
		nullable(schema)
	}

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

// problemContent moves an error body that is the Problem schema to
// application/problem+json, as apperrors.WriteProblem sends it (swag writes
// every body under @Produce's own type, a CSV route's errors too). A file body
// is a string: swag's "file" is no type of OpenAPI 3.1. core's document does
// the same.
func problemContent(item any) {
	m, ok := item.(map[string]any)
	if !ok {
		return
	}
	for _, method := range methods {
		op, ok := m[method].(map[string]any)
		if !ok {
			continue
		}
		responses, _ := op["responses"].(map[string]any)
		for _, response := range responses {
			r, _ := response.(map[string]any)
			content, _ := r["content"].(map[string]any)
			if len(content) != 1 {
				continue
			}
			for mediaType, body := range content {
				media, _ := body.(map[string]any)
				schema, _ := media["schema"].(map[string]any)
				if schema["type"] == "file" {
					schema["type"] = "string"
				}
				if schema["$ref"] == "#/components/schemas/Problem" {
					delete(content, mediaType)
					content[ProblemContentType] = media
				}
				break
			}
		}
	}
}

// ProblemContentType is the media type of every error body
// (apperrors.ProblemContentType; not imported, so the generator stays apart
// from the service).
const ProblemContentType = "application/problem+json"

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

// nullable says in OpenAPI 3.1's own terms that a property marked x-nullable
// may be null: type [string, null], or for a field that is another schema
// anyOf it and null. swag leaves the mark as an extension, which a generated
// client does not read.
func nullable(schema any) {
	s, _ := schema.(map[string]any)
	properties, _ := s["properties"].(map[string]any)
	for _, property := range properties {
		p, _ := property.(map[string]any)
		if p["x-nullable"] != true {
			continue
		}
		if ref, ok := p["$ref"]; ok {
			delete(p, "$ref")
			p["anyOf"] = []any{map[string]any{"$ref": ref}, map[string]any{"type": "null"}}
		} else if kind, ok := p["type"].(string); ok {
			p["type"] = []any{kind, "null"}
		} else {
			continue
		}
		delete(p, "x-nullable")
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
