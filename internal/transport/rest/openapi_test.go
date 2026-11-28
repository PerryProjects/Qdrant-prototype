package rest_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/perryprojects/qdrant-prototype/internal/config"
	"github.com/perryprojects/qdrant-prototype/internal/logging"
	"github.com/perryprojects/qdrant-prototype/internal/transport/rest"
)

// The committed OpenAPI spec is generated from annotations; this test fails when a route is added,
// removed or renamed without regenerating it (`task docs`).
func TestOpenAPISpecMatchesTheRegisteredRoutes(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Auth.LoginRatePerMin = 0
	srv, err := rest.New(rest.Deps{Log: logging.Nop()}, cfg.HTTP, cfg.Auth, "")
	if err != nil {
		t.Fatal(err)
	}
	registered := registeredAPIRoutes(srv)
	documented := documentedRoutes(t, srv)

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

// registeredAPIRoutes returns "METHOD /path/{param}" for every /api/v1 route of the router.
func registeredAPIRoutes(srv *rest.Server) map[string]bool {
	const prefix = "/api/v1"
	out := map[string]bool{}
	for _, r := range rest.RegisteredRoutes(srv) {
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
		out[r.Method+" "+path] = true
	}
	return out
}

// documentedRoutes reads the spec as the server serves it and checks its header and operation IDs.
func documentedRoutes(t *testing.T, srv *rest.Server) map[string]bool {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/openapi.json", http.NoBody))
	var spec struct {
		Swagger  string `json:"swagger"`
		BasePath string `json:"basePath"`
		Paths    map[string]map[string]struct {
			OperationID string `json:"operationId"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &spec); err != nil {
		t.Fatalf("the served spec is not valid JSON: %v", err)
	}
	if spec.Swagger != "2.0" || spec.BasePath != "/api/v1" {
		t.Fatalf("unexpected spec header: swagger=%q basePath=%q", spec.Swagger, spec.BasePath)
	}
	out := map[string]bool{}
	for path, ops := range spec.Paths {
		for method, op := range ops {
			out[strings.ToUpper(method)+" "+path] = true
			if op.OperationID == "" {
				t.Errorf("%s %s has no operationId", method, path)
			}
		}
	}
	return out
}
