// Package config reads the service configuration from environment variables.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	HTTPAddr    string
	DatabaseURL string

	S3Endpoint        string // host:port, used by API and worker
	S3PublicEndpoint  string // host:port used in presigned URLs (what the *client* can reach); defaults to S3Endpoint
	S3PublicUseSSL    bool
	S3AccessKey       string
	S3SecretKey       string
	S3Bucket          string
	S3Region          string
	S3UseSSL          bool
	PresignTTL        time.Duration
	MaxUploadBytes    int64
	QdrantURL         string
	QdrantAPIKey      string
	QdrantCollection  string
	EmbedderAddr      string // host:port of the sidecar's gRPC endpoint
	AMQPURL           string
	WorkerConcurrency int           // batches processed in parallel
	WorkerBatchSize   int           // max images per batch (one sidecar call, one Qdrant upsert)
	WorkerBatchWait   time.Duration // wait for more jobs after the first one arrived
	MaxAttempts       int
	RetryDelay        time.Duration
	// AdminToken enables and protects /admin/*. Empty disables the admin endpoints.
	AdminToken string
}

func get(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func getInt(key string, def int) (int, error) {
	v := get(key, "")
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s=%q: %w", key, v, err)
	}
	return n, nil
}

func getBool(key string, def bool) (bool, error) {
	v := get(key, "")
	if v == "" {
		return def, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s=%q: %w", key, v, err)
	}
	return b, nil
}

func getDuration(key string, def time.Duration) (time.Duration, error) {
	v := get(key, "")
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s=%q: %w", key, v, err)
	}
	return d, nil
}

// Load reads and validates the configuration.
func Load() (*Config, error) {
	c := &Config{
		HTTPAddr:         get("HTTP_ADDR", ":8080"),
		DatabaseURL:      get("DATABASE_URL", ""),
		S3Endpoint:       get("S3_ENDPOINT", ""),
		S3PublicEndpoint: get("S3_PUBLIC_ENDPOINT", ""),
		S3AccessKey:      get("S3_ACCESS_KEY", ""),
		S3SecretKey:      get("S3_SECRET_KEY", ""),
		S3Bucket:         get("S3_BUCKET", "images"),
		S3Region:         get("S3_REGION", "us-east-1"),
		QdrantURL:        strings.TrimRight(get("QDRANT_URL", "http://localhost:6333"), "/"),
		QdrantAPIKey:     get("QDRANT_API_KEY", ""),
		QdrantCollection: get("QDRANT_COLLECTION", "images"),
		EmbedderAddr:     get("EMBEDDER_ADDR", "localhost:8082"),
		AMQPURL:          get("AMQP_URL", ""),
		AdminToken:       get("ADMIN_TOKEN", ""),
	}
	var err error
	if c.S3UseSSL, err = getBool("S3_USE_SSL", false); err != nil {
		return nil, err
	}
	if c.S3PublicUseSSL, err = getBool("S3_PUBLIC_USE_SSL", c.S3UseSSL); err != nil {
		return nil, err
	}
	if c.PresignTTL, err = getDuration("PRESIGN_TTL", 15*time.Minute); err != nil {
		return nil, err
	}
	if c.RetryDelay, err = getDuration("RETRY_DELAY", 30*time.Second); err != nil {
		return nil, err
	}
	if c.WorkerBatchWait, err = getDuration("WORKER_BATCH_WAIT", 100*time.Millisecond); err != nil {
		return nil, err
	}
	var maxUpload int
	if maxUpload, err = getInt("MAX_UPLOAD_BYTES", 25<<20); err != nil {
		return nil, err
	}
	c.MaxUploadBytes = int64(maxUpload)
	if c.WorkerConcurrency, err = getInt("WORKER_CONCURRENCY", 2); err != nil {
		return nil, err
	}
	if c.WorkerBatchSize, err = getInt("WORKER_BATCH_SIZE", 8); err != nil {
		return nil, err
	}
	if c.MaxAttempts, err = getInt("MAX_ATTEMPTS", 5); err != nil {
		return nil, err
	}
	if c.S3PublicEndpoint == "" {
		c.S3PublicEndpoint = c.S3Endpoint
	}

	var missing []string
	for k, v := range map[string]string{
		"DATABASE_URL": c.DatabaseURL, "S3_ENDPOINT": c.S3Endpoint, "S3_ACCESS_KEY": c.S3AccessKey,
		"S3_SECRET_KEY": c.S3SecretKey, "AMQP_URL": c.AMQPURL,
	} {
		if v == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing required environment variables: %s", strings.Join(missing, ", "))
	}
	if c.WorkerConcurrency < 1 || c.WorkerBatchSize < 1 || c.WorkerBatchWait < 0 || c.MaxAttempts < 1 || c.PresignTTL <= 0 || c.MaxUploadBytes < 1 {
		return nil, fmt.Errorf("WORKER_CONCURRENCY, WORKER_BATCH_SIZE, MAX_ATTEMPTS, PRESIGN_TTL and MAX_UPLOAD_BYTES must be positive")
	}
	return c, nil
}
