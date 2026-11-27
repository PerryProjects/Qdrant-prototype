// Package rest is the HTTP transport: an Echo v5 server exposing the JSON API under /api/v1 and serving
// the single-page frontend.
//
// The API description is generated from the annotations in openapi.go with go-swagger (`task docs`,
// OpenAPI 2.0), embedded into the binary and served at /api/v1/openapi.json.
package rest
