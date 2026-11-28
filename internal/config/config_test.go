package config_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/perryprojects/qdrant-prototype/internal/config"
)

// clearEnv removes every variable that could leak in from the test environment.
func clearEnv(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		for _, p := range []string{"LOG_", "HTTP_", "AUTH_", "POSTGRES_", "S3_", "QDRANT_", "EMBEDDER_", "RABBITMQ_", "WORKER_", "SEARCH_", "TRANSLATE_"} {
			if strings.HasPrefix(k, p) {
				t.Setenv(k, "")
			}
		}
	}
}

//nolint:paralleltest // clearEnv uses t.Setenv, which cannot be combined with t.Parallel
func TestDefaults(t *testing.T) {
	clearEnv(t)
	c, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	if c.HTTP.Addr != "127.0.0.1:8080" || c.Auth.AccessTTL != 15*time.Minute || c.Worker.BatchSize != 8 ||
		c.Embedder.Addr != "localhost:8082" || c.Qdrant.Collection != "images" || !c.Auth.CookieSecure ||
		c.HTTP.MaxUploadBytes != 25<<20 || c.HTTP.ShutdownDelay != 0 ||
		c.Search.MinScore != 0.07 || c.Search.RelativeScore != 0.7 || c.Search.CacheSize != 1000 {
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
	t.Setenv("HTTP_TRUSTED_PROXIES", "10.0.0.0/8, 192.168.0.0/16 ,")
	c, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	if c.HTTP.Addr != ":9090" ||
		c.S3.PublicEndpoint != "localhost:9000" ||
		c.Worker.BatchWait != 250*time.Millisecond ||
		c.Worker.BatchSize != 32 ||
		c.Auth.CookieSecure ||
		c.Postgres.URL != "postgres://x" {
		t.Fatalf("env not applied: %+v", c)
	}
	if got := c.HTTP.TrustedProxies; len(got) != 2 || got[0] != "10.0.0.0/8" || got[1] != "192.168.0.0/16" {
		t.Fatalf("trusted proxies = %q", got)
	}
}

func TestEnvironmentBeatsFileBeatsDefaults(t *testing.T) {
	clearEnv(t)
	file := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(
		file,
		[]byte("log:\n  level: debug\nhttp:\n  addr: ':7000'\nqdrant:\n  collection: from-file\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HTTP_ADDR", ":7001")
	c, err := config.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	if c.Log.Level != "debug" || c.HTTP.Addr != ":7001" || c.Qdrant.Collection != "from-file" ||
		c.Log.Format != "json" {
		t.Fatalf(
			"precedence wrong: level=%s addr=%s collection=%s format=%s",
			c.Log.Level,
			c.HTTP.Addr,
			c.Qdrant.Collection,
			c.Log.Format,
		)
	}
}

func TestBadInputsFailLoudly(t *testing.T) {
	clearEnv(t)
	if _, err := config.Load("/does/not/exist.yaml"); err == nil {
		t.Error("a missing explicit config file must be an error")
	}
	dir := t.TempDir()
	typo := filepath.Join(dir, "typo.yaml")
	_ = os.WriteFile(typo, []byte("http:\n  adr: ':1'\n"), 0o600)
	if _, err := config.Load(typo); err == nil {
		t.Error("an unknown key (typo) must be rejected, not silently ignored")
	}
	t.Setenv("WORKER_BATCH_WAIT", "soon")
	if _, err := config.Load(""); err == nil {
		t.Error("an invalid duration must be rejected")
	}
}

func TestValidateReportsEverythingNeeded(t *testing.T) {
	clearEnv(t)
	c, _ := config.Load("")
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
	c, _ = config.Load("")
	if err = c.Validate(config.NeedPostgres | config.NeedRabbitMQ); err != nil {
		t.Fatalf("worker-only needs: %v", err)
	}
	t.Setenv("AUTH_JWT_SECRET", "short")
	c, _ = config.Load("")
	if err = c.Validate(config.NeedAuth); err == nil || !strings.Contains(err.Error(), "32 bytes") {
		t.Fatalf("short secret must be rejected: %v", err)
	}
	t.Setenv("AUTH_JWT_SECRET", strings.Repeat("k", 32))
	t.Setenv("AUTH_BOOTSTRAP_EMAIL", "a@b.c")
	c, _ = config.Load("")
	if err = c.Validate(config.NeedAuth); err == nil || !strings.Contains(err.Error(), "both or neither") {
		t.Fatalf("half-configured bootstrap must be rejected: %v", err)
	}
	t.Setenv("HTTP_SHUTDOWN_DELAY", "-1s")
	c, _ = config.Load("")
	if err = c.Validate(config.NeedHTTP); err == nil || !strings.Contains(err.Error(), "shutdown_delay") {
		t.Fatalf("a negative shutdown delay must be rejected: %v", err)
	}
}

func TestPublicS3EndpointFallback(t *testing.T) {
	clearEnv(t)
	t.Setenv("S3_ENDPOINT", "minio:9000")
	t.Setenv("S3_USE_SSL", "true")
	c, _ := config.Load("")
	if ep, ssl := c.S3.Public(); ep != "minio:9000" || !ssl {
		t.Fatalf("fallback = %s %v", ep, ssl)
	}
	t.Setenv("S3_PUBLIC_ENDPOINT", "files.example.com")
	t.Setenv("S3_PUBLIC_USE_SSL", "true")
	c, _ = config.Load("")
	if ep, ssl := c.S3.Public(); ep != "files.example.com" || !ssl {
		t.Fatalf("explicit = %s %v", ep, ssl)
	}
}

// Compose passes SEARCH_MIN_SCORE and SEARCH_RELATIVE_SCORE even when they are unset in deploy/.env, as empty
// strings; those must keep the defaults instead of turning the cut-offs off.
func TestEmptySearchVariablesKeepTheDefaults(t *testing.T) {
	clearEnv(t)
	t.Setenv("SEARCH_MIN_SCORE", "")
	t.Setenv("SEARCH_RELATIVE_SCORE", "")
	c, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	if c.Search.MinScore != 0.07 || c.Search.RelativeScore != 0.7 {
		t.Fatalf("min=%v relative=%v", c.Search.MinScore, c.Search.RelativeScore)
	}
	t.Setenv("SEARCH_MIN_SCORE", "0.08")
	t.Setenv("SEARCH_RELATIVE_SCORE", "0.5")
	if c, err = config.Load(""); err != nil || c.Search.MinScore != 0.08 || c.Search.RelativeScore != 0.5 {
		t.Fatalf("set values must apply: %+v %v", c.Search, err)
	}
}

func TestTranslateIsOffByDefaultAndValidatedWhenOn(t *testing.T) {
	clearEnv(t)
	c, err := config.Load("")
	if err != nil || c.Translate.URL != "" || c.Translate.Timeout != 3*time.Second {
		t.Fatalf("defaults: %+v %v", c.Translate, err)
	}
	t.Setenv("TRANSLATE_URL", "http://translate:8000")
	t.Setenv("TRANSLATE_TIMEOUT", "0s")
	c, _ = config.Load("")
	if err = c.Validate(config.NeedEmbedder); err == nil || !strings.Contains(err.Error(), "translate.timeout") {
		t.Fatalf("a zero timeout must be rejected: %v", err)
	}
	t.Setenv("TRANSLATE_TIMEOUT", "2s")
	c, _ = config.Load("")
	if err = c.Validate(config.NeedEmbedder); err != nil && strings.Contains(err.Error(), "translate") {
		t.Fatalf("valid translate settings: %v", err)
	}
}

//nolint:paralleltest // clearEnv uses t.Setenv
func TestDefaultIsTheLoadedConfigWithoutEnvironment(t *testing.T) {
	clearEnv(t)
	c, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	if d := config.Default(); !reflect.DeepEqual(c, d) {
		t.Fatalf("Default() = %+v, Load = %+v", d, c)
	}
}
