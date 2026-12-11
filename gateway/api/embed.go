// Package api хранит спецификацию HTTP API gateway (openapi.yaml) и встраивает её в бинарь:
// gateway отдаёт её по GET /swagger/openapi.yaml, а Swagger UI на GET /swagger/ читает её оттуда.
package api

import _ "embed"

// OpenAPISpec - содержимое openapi.yaml (OpenAPI 3.0), встроенное при сборке.
//
//go:embed openapi.yaml
var OpenAPISpec []byte
