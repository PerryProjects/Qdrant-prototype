package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"

	"github.com/perryprojects/qdrant-prototype/internal/config"
)

// clearEnv removes every variable that could leak in from the test environment.
func clearEnv(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		for _, p := range []string{"LOG_", "HTTP_", "AUTH_", "POSTGRES_", "S3_", "QDRANT_", "EMBEDDER_", "RABBITMQ_", "WORKER_", "SEARCH_"} {
			if strings.HasPrefix(k, p) {
				t.Setenv(k, "")
			}
		}
	}
}

func TestDefaults(t *testing.T) {
	clearEnv(t)
	c, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.HTTP.Addr != "127.0.0.1:8080" || c.Auth.AccessTTL != 15*time.Minute || c.Worker.BatchSize != 8 ||
		c.Embedder.Addr != "localhost:8082" || c.Qdrant.Collection != "images" || !c.Auth.CookieSecure ||
		c.HTTP.MaxUploadBytes != 25<<20 || c.Search.CacheSize != 1024 {
		t.Fatalf("unexpected defaults: %+v", c)
	}
}

func TestEnvironmentOverridesNestedKeys(t *testing.T) {
	clearEnv(t)
	t.Setenv("HTTP_ADDR", ":9090")
	t.Setenv("S3_PUBLIC_ENDPOINT", "localhost:9000")
	t.Setenv("WORKER_BATCH_WAIT", "250ms")
	t.Setenv("WORKER_BATCH_SIZE", "32")
	t.Setenv("AUTH_COOKIE_SECURE", "false")
	t.Setenv("POSTGRES_URL", "postgres://x")
	t.Setenv("HTTP_CORS_ORIGINS", "https://a.example.com, https://b.example.com ,")
	c, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.HTTP.Addr != ":9090" || c.S3.PublicEndpoint != "localhost:9000" || c.Worker.BatchWait != 250*time.Millisecond ||
		c.Worker.BatchSize != 32 || c.Auth.CookieSecure || c.Postgres.URL != "postgres://x" {
		t.Fatalf("env not applied: %+v", c)
	}
	if got := c.HTTP.CORSOrigins; len(got) != 2 || got[0] != "https://a.example.com" || got[1] != "https://b.example.com" {
		t.Fatalf("cors origins = %q", got)
	}
}

func TestFilePrecedenceAndFlags(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "c.yaml")
	if err := os.WriteFile(file, []byte("log:\n  level: debug\nhttp:\n  addr: ':7000'\nqdrant:\n  collection: from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HTTP_ADDR", ":7001") // env beats the file

	fs := pflag.NewFlagSet("t", pflag.ContinueOnError)
	fs.String("log.level", "", "")
	fs.String("qdrant.collection", "", "")
	if err := fs.Parse([]string{"--log.level=warn"}); err != nil { // flag beats the file; unset flags do not override
		t.Fatal(err)
	}
	c, err := config.Load(config.WithFile(file), config.WithFlags(fs))
	if err != nil {
		t.Fatal(err)
	}
	if c.Log.Level != "warn" || c.HTTP.Addr != ":7001" || c.Qdrant.Collection != "from-file" {
		t.Fatalf("precedence wrong: level=%s addr=%s collection=%s", c.Log.Level, c.HTTP.Addr, c.Qdrant.Collection)
	}
}

func TestBadInputsFailLoudly(t *testing.T) {
	clearEnv(t)
	if _, err := config.Load(config.WithFile("/does/not/exist.yaml")); err == nil {
		t.Error("a missing explicit config file must be an error")
	}
	dir := t.TempDir()
	typo := filepath.Join(dir, "typo.yaml")
	_ = os.WriteFile(typo, []byte("http:\n  adr: ':1'\n"), 0o600)
	if _, err := config.Load(config.WithFile(typo)); err == nil {
		t.Error("an unknown key (typo) must be rejected, not silently ignored")
	}
	t.Setenv("WORKER_BATCH_WAIT", "soon")
	if _, err := config.Load(); err == nil {
		t.Error("an invalid duration must be rejected")
	}
}

func TestValidateReportsEverythingNeeded(t *testing.T) {
	clearEnv(t)
	c, _ := config.Load()
	err := c.Validate(config.NeedPostgres | config.NeedS3 | config.NeedRabbitMQ | config.NeedAuth)
	if err == nil {
		t.Fatal("empty config must not validate")
	}
	for _, want := range []string{"postgres.url", "s3.endpoint", "rabbitmq.url", "auth.jwt_secret"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should mention %s: %v", want, err)
		}
	}
	// Only what is needed is checked: a worker does not need a JWT secret.
	t.Setenv("POSTGRES_URL", "postgres://x")
	t.Setenv("RABBITMQ_URL", "amqp://x")
	c, _ = config.Load()
	if err := c.Validate(config.NeedPostgres | config.NeedRabbitMQ); err != nil {
		t.Fatalf("worker-only needs: %v", err)
	}
	t.Setenv("AUTH_JWT_SECRET", "short")
	c, _ = config.Load()
	if err := c.Validate(config.NeedAuth); err == nil || !strings.Contains(err.Error(), "32 bytes") {
		t.Fatalf("short secret must be rejected: %v", err)
	}
	t.Setenv("AUTH_JWT_SECRET", strings.Repeat("k", 32))
	t.Setenv("AUTH_BOOTSTRAP_EMAIL", "a@b.c")
	c, _ = config.Load()
	if err := c.Validate(config.NeedAuth); err == nil || !strings.Contains(err.Error(), "both or neither") {
		t.Fatalf("half-configured bootstrap must be rejected: %v", err)
	}
	t.Setenv("HTTP_CORS_ORIGINS", "not-a-url")
	c, _ = config.Load()
	if err := c.Validate(config.NeedHTTP); err == nil || !strings.Contains(err.Error(), "cors_origins") {
		t.Fatalf("bad CORS origin must be rejected: %v", err)
	}
}

func TestPublicS3EndpointFallback(t *testing.T) {
	clearEnv(t)
	t.Setenv("S3_ENDPOINT", "minio:9000")
	t.Setenv("S3_USE_SSL", "true")
	c, _ := config.Load()
	if ep, ssl := c.PublicS3Endpoint(); ep != "minio:9000" || !ssl {
		t.Fatalf("fallback = %s %v", ep, ssl)
	}
	t.Setenv("S3_PUBLIC_ENDPOINT", "files.example.com")
	t.Setenv("S3_PUBLIC_USE_SSL", "true")
	c, _ = config.Load()
	if ep, ssl := c.PublicS3Endpoint(); ep != "files.example.com" || !ssl {
		t.Fatalf("explicit = %s %v", ep, ssl)
	}
}
