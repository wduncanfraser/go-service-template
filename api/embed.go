// Package apispec embeds the bundled OpenAPI spec (api/openapi/todo.yaml), which is generated from
// contracts/ by contracts/build.sh. The server uses it to validate requests and serve /swagger.
package apispec

import _ "embed"

// TodoYAML is the bundled Todo API spec.
//
//go:embed openapi/todo.yaml
var TodoYAML []byte
