// Package api embeds the API contract so the server can serve it and
// tests can validate traffic against it.
package api

import _ "embed"

// OpenAPI is api/openapi.yaml, the API's request/response contract.
//
//go:embed openapi.yaml
var OpenAPI []byte
