package rest

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/perryprojects/qdrant-prototype/internal/logging"
)

// The committed OpenAPI spec is generated from annotations; this test fails when a route is added,
// removed or renamed without regenerating it (`task docs`).
func TestOpenAPISpecMatchesTheRegisteredRoutes(t *testing.T) {
	srv, err := New(Deps{Log: logging.Nop()}, WithLoginRateLimit(0))
	if err != nil {
		t.Fatal(err)
	}

	registered := map[string]bool{}
	for _, r := range srv.echo.Router().Routes() {
		const prefix = "/api/v1"
		switch r.Method {
		case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		default:
			continue // Echo registers not-found/method-not-allowed handlers for middleware groups
		}
		if !strings.HasPrefix(r.Path, prefix+"/") || strings.Contains(r.Path, "*") {
			continue // health checks and the SPA catch-all
		}
		path := strings.TrimPrefix(r.Path, prefix)
		for _, p := range r.Parameters {
			path = strings.ReplaceAll(path, ":"+p, "{"+p+"}")
		}
		registered[r.Method+" "+path] = true
	}

	var spec struct {
		Swagger  string `json:"swagger"`
		BasePath string `json:"basePath"`
		Paths    map[string]map[string]struct {
			OperationID string `json:"operationId"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(openAPISpec, &spec); err != nil {
		t.Fatalf("embedded spec is not valid JSON: %v", err)
	}
	if spec.Swagger != "2.0" || spec.BasePath != "/api/v1" {
		t.Fatalf("unexpected spec header: swagger=%q basePath=%q", spec.Swagger, spec.BasePath)
	}
	documented := map[string]bool{}
	for path, ops := range spec.Paths {
		for method, op := range ops {
			documented[strings.ToUpper(method)+" "+path] = true
			if op.OperationID == "" {
				t.Errorf("%s %s has no operationId", method, path)
			}
		}
	}

	for r := range registered {
		if !documented[r] {
			t.Errorf("route %q is registered but missing from the OpenAPI spec: run `task docs`", r)
		}
	}
	for d := range documented {
		if !registered[d] {
			t.Errorf("route %q is in the OpenAPI spec but not registered: run `task docs`", d)
		}
	}
	if len(registered) < 10 {
		t.Fatalf("only %d API routes found, the route discovery is broken: %v", len(registered), registered)
	}
}
