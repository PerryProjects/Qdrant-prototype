package config_test

import (
	"strings"
	"testing"
	"time"

	"github.com/perryprojects/qdrant-prototype/internal/config"
)

var allKeys = []string{
	"HTTP_ADDR", "DATABASE_URL", "S3_ENDPOINT", "S3_PUBLIC_ENDPOINT", "S3_PUBLIC_USE_SSL", "S3_ACCESS_KEY", "S3_SECRET_KEY",
	"S3_BUCKET", "S3_REGION", "S3_USE_SSL", "PRESIGN_TTL", "MAX_UPLOAD_BYTES", "QDRANT_URL", "QDRANT_API_KEY",
	"QDRANT_COLLECTION", "EMBEDDER_URL", "AMQP_URL", "WORKER_CONCURRENCY", "MAX_ATTEMPTS", "RETRY_DELAY", "ADMIN_TOKEN",
}

// clean makes the test independent of the ambient environment.
func clean(t *testing.T) {
	t.Helper()
	for _, k := range allKeys {
		t.Setenv(k, "")
	}
}

func required(t *testing.T) {
	t.Helper()
	clean(t)
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("S3_ENDPOINT", "minio:9000")
	t.Setenv("S3_ACCESS_KEY", "k")
	t.Setenv("S3_SECRET_KEY", "s")
	t.Setenv("AMQP_URL", "amqp://x")
}

func TestDefaultsAndPublicEndpointFallback(t *testing.T) {
	required(t)
	c, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.S3PublicEndpoint != "minio:9000" || c.PresignTTL != 15*time.Minute || c.WorkerConcurrency != 4 ||
		c.MaxAttempts != 5 || c.QdrantCollection != "images" || c.AdminToken != "" || c.MaxUploadBytes != 25<<20 {
		t.Fatalf("unexpected defaults: %+v", c)
	}
}

func TestOverridesAndTrimming(t *testing.T) {
	required(t)
	t.Setenv("QDRANT_URL", "http://q:6333/")
	t.Setenv("S3_PUBLIC_ENDPOINT", "localhost:9000")
	t.Setenv("RETRY_DELAY", "5s")
	t.Setenv("WORKER_CONCURRENCY", "8")
	c, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.QdrantURL != "http://q:6333" || c.S3PublicEndpoint != "localhost:9000" || c.RetryDelay != 5*time.Second || c.WorkerConcurrency != 8 {
		t.Fatalf("%+v", c)
	}
}

func TestValidation(t *testing.T) {
	clean(t)
	if _, err := config.Load(); err == nil || !strings.Contains(err.Error(), "DATABASE_URL") || !strings.Contains(err.Error(), "AMQP_URL") {
		t.Fatalf("want error listing missing vars, got %v", err)
	}
	required(t)
	for k, v := range map[string]string{"WORKER_CONCURRENCY": "0", "MAX_ATTEMPTS": "x", "PRESIGN_TTL": "soon", "S3_USE_SSL": "maybe"} {
		t.Run(k, func(t *testing.T) {
			required(t)
			t.Setenv(k, v)
			if _, err := config.Load(); err == nil {
				t.Fatalf("%s=%s must be rejected", k, v)
			}
		})
	}
}
