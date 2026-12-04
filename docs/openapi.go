package docs

import _ "embed"

// OpenAPI is the document SkyNotify serves at /docs/openapi.json: swag's
// swagger.json merged with the *-public.openapi.yaml documents by
// internal/apidoc (`make docs`). Not written by swag.
//
//go:embed openapi.json
var OpenAPI []byte
