// Package realm puts this deployment's realm in the OAuth addresses of the
// OpenAPI document SkyNotify serves (ADR-0102 decision 7.8). It is apart from
// internal/apidoc, which builds the document at build time and reads YAML:
// the service imports only this package, so no YAML library is in its binary.
package realm

import "strings"

// Annotated is the realm main.go's annotations name in the OAuth addresses;
// Document puts this deployment's realm in its place.
const Annotated = "https://e.yildizskylab.com/realms/e-skylab"

// Document is the document with this deployment's realm (KEYCLOAK_REALM_URL,
// the issuer the service already checks tokens against) in its OAuth
// addresses. An empty realm leaves the document as built.
func Document(document []byte, realm string) string {
	realm = strings.TrimRight(realm, "/")
	if realm == "" || realm == Annotated {
		return string(document)
	}
	return strings.ReplaceAll(string(document), `"`+Annotated+`/`, `"`+realm+`/`)
}
