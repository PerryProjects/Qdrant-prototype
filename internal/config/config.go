// Package config loads and validates the configuration with viper. Values come, in increasing
// priority, from built-in defaults, an optional config file and environment variables.
//
// Environment variables are the upper-cased key path with dots replaced by underscores, e.g.
// `http.addr` -> HTTP_ADDR, `s3.public_endpoint` -> S3_PUBLIC_ENDPOINT.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// minJWTSecretLen is the shortest accepted HMAC secret (256 bit for HS256).
const minJWTSecretLen = 32

// Config is the complete application configuration.
type Config struct {
	Log       Log       `mapstructure:"log"`
	HTTP      HTTP      `mapstructure:"http"`
	Auth      Auth      `mapstructure:"auth"`
	Postgres  Postgres  `mapstructure:"postgres"`
	S3        S3        `mapstructure:"s3"`
	Qdrant    Qdrant    `mapstructure:"qdrant"`
	Embedder  Embedder  `mapstructure:"embedder"`
	Search    Search    `mapstructure:"search"`
	Translate Translate `mapstructure:"translate"`
	RabbitMQ  RabbitMQ  `mapstructure:"rabbitmq"`
	Worker    Worker    `mapstructure:"worker"`
}

type Log struct {
	Level  string `mapstructure:"level"`  // debug|info|warn|error
	Format string `mapstructure:"format"` // json|console
}

type HTTP struct {
	Addr              string        `mapstructure:"addr"`
	ReadHeaderTimeout time.Duration `mapstructure:"read_header_timeout"`
	ReadTimeout       time.Duration `mapstructure:"read_timeout"`
	WriteTimeout      time.Duration `mapstructure:"write_timeout"`
	IdleTimeout       time.Duration `mapstructure:"idle_timeout"`
	// ShutdownDelay is how long the pod keeps serving, but reports "not ready", after SIGTERM so the load
	// balancer can stop sending new requests before the graceful shutdown starts. ShutdownTimeout then
	// bounds the draining of in-flight requests. Keep both below the pod's terminationGracePeriodSeconds.
	ShutdownDelay   time.Duration `mapstructure:"shutdown_delay"`
	ShutdownTimeout time.Duration `mapstructure:"shutdown_timeout"`
	MaxUploadBytes  int64         `mapstructure:"max_upload_bytes"`
	TrustedProxies  []string      `mapstructure:"trusted_proxies"`
}

type Auth struct {
	JWTSecret         string        `mapstructure:"jwt_secret"`
	Issuer            string        `mapstructure:"issuer"`
	Audience          string        `mapstructure:"audience"`
	AccessTTL         time.Duration `mapstructure:"access_ttl"`
	RefreshTTL        time.Duration `mapstructure:"refresh_ttl"`
	CookieSecure      bool          `mapstructure:"cookie_secure"`
	LoginRatePerMin   int           `mapstructure:"login_rate_per_min"` // per client IP; 0 disables
	BootstrapEmail    string        `mapstructure:"bootstrap_email"`    // creates this admin on `serve` if no user exists
	BootstrapPassword string        `mapstructure:"bootstrap_password"`
}

// Search tunes which results are shown. The scores are cosine similarities, whose scale depends on the
// model: the defaults suit SigLIP 2 Base (measured on a labelled set of ~180 images); set both cut-offs to 0
// for another model until you have measured it.
type Search struct {
	MinScore      float64 `mapstructure:"min_score"`      // hits below this cosine similarity are dropped; 0 = off
	RelativeScore float64 `mapstructure:"relative_score"` // hits below this fraction of the best hit are dropped; 0 = off
	CacheSize     int     `mapstructure:"cache_size"`     // distinct query embeddings kept in memory; 0 = off
}

// Translate configures the optional query translation (the translator service of this repository). Empty URL = off.
type Translate struct {
	URL     string        `mapstructure:"url"`     // base URL of the translation service, e.g. http://translate:8000
	Timeout time.Duration `mapstructure:"timeout"` // one translation; a slower service counts as unavailable
}

type Postgres struct {
	URL                string        `mapstructure:"url"`
	MaxOpenConns       int           `mapstructure:"max_open_conns"`
	MaxIdleConns       int           `mapstructure:"max_idle_conns"`
	ConnMaxLifetime    time.Duration `mapstructure:"conn_max_lifetime"`
	SlowQueryThreshold time.Duration `mapstructure:"slow_query_threshold"`
}

type S3 struct {
	Endpoint       string        `mapstructure:"endpoint"`        // host:port used for data transfer
	PublicEndpoint string        `mapstructure:"public_endpoint"` // host:port clients can reach (presigned URLs); default: endpoint
	PublicUseSSL   bool          `mapstructure:"public_use_ssl"`
	AccessKey      string        `mapstructure:"access_key"`
	SecretKey      string        `mapstructure:"secret_key"`
	Bucket         string        `mapstructure:"bucket"`
	Region         string        `mapstructure:"region"`
	UseSSL         bool          `mapstructure:"use_ssl"`
	PresignTTL     time.Duration `mapstructure:"presign_ttl"`
}

type Qdrant struct {
	URL        string `mapstructure:"url"`
	APIKey     string `mapstructure:"api_key"`
	Collection string `mapstructure:"collection"`
}

type Embedder struct {
	Addr string `mapstructure:"addr"` // host:port of the sidecar's gRPC endpoint
}

type RabbitMQ struct {
	URL string `mapstructure:"url"`
}

type Worker struct {
	Concurrency int           `mapstructure:"concurrency"` // batches processed in parallel
	BatchSize   int           `mapstructure:"batch_size"`
	BatchWait   time.Duration `mapstructure:"batch_wait"`
	MaxAttempts int           `mapstructure:"max_attempts"`
	RetryDelay  time.Duration `mapstructure:"retry_delay"`
}

// Need names the backends a command uses; Validate only checks what is needed.
type Need uint

const (
	NeedPostgres Need = 1 << iota
	NeedS3
	NeedQdrant
	NeedEmbedder
	NeedRabbitMQ
	NeedAuth
	NeedHTTP
)

// Validate checks the settings required for the given needs. All problems are reported together.
func (c *Config) Validate(needs Need) error {
	var errs []error
	req := func(cond bool, key, why string) {
		if !cond {
			errs = append(errs, fmt.Errorf("%s: %s", key, why))
		}
	}
	if needs&NeedPostgres != 0 {
		req(c.Postgres.URL != "", "postgres.url", "required (env POSTGRES_URL)")
		req(c.Postgres.MaxOpenConns > 0, "postgres.max_open_conns", "must be > 0")
	}
	if needs&NeedS3 != 0 {
		req(c.S3.Endpoint != "", "s3.endpoint", "required (env S3_ENDPOINT)")
		req(c.S3.AccessKey != "" && c.S3.SecretKey != "", "s3.access_key/secret_key", "required")
		req(c.S3.Bucket != "", "s3.bucket", "required")
		req(c.S3.PresignTTL > 0, "s3.presign_ttl", "must be > 0")
	}
	if needs&NeedQdrant != 0 {
		req(validURL(c.Qdrant.URL), "qdrant.url", "must be an http(s) URL")
		req(c.Qdrant.Collection != "", "qdrant.collection", "required")
	}
	if needs&NeedEmbedder != 0 {
		req(c.Embedder.Addr != "", "embedder.addr", "required (host:port of the gRPC endpoint)")
		req(c.Search.MinScore >= 0 && c.Search.MinScore <= 1, "search.min_score", "must be between 0 and 1")
		req(
			c.Search.RelativeScore >= 0 && c.Search.RelativeScore <= 1,
			"search.relative_score",
			"must be between 0 and 1",
		)
		req(c.Search.CacheSize >= 0, "search.cache_size", "must not be negative")
		if c.Translate.URL != "" {
			req(c.Translate.Timeout > 0, "translate.timeout", "must be > 0")
		}
	}
	if needs&NeedRabbitMQ != 0 {
		req(c.RabbitMQ.URL != "", "rabbitmq.url", "required (env RABBITMQ_URL)")
		req(
			c.Worker.Concurrency > 0 && c.Worker.BatchSize > 0 && c.Worker.MaxAttempts > 0,
			"worker.*",
			"concurrency, batch_size and max_attempts must be > 0",
		)
		req(
			c.Worker.BatchWait >= 0 && c.Worker.RetryDelay >= 0,
			"worker.*",
			"batch_wait and retry_delay must not be negative",
		)
	}
	if needs&NeedAuth != 0 {
		req(
			len(c.Auth.JWTSecret) >= minJWTSecretLen,
			"auth.jwt_secret",
			"required, at least 32 bytes (env AUTH_JWT_SECRET); generate with `openssl rand -base64 48`",
		)
		req(c.Auth.Issuer != "" && c.Auth.Audience != "", "auth.issuer/audience", "required")
		req(
			c.Auth.AccessTTL > 0 && c.Auth.RefreshTTL > c.Auth.AccessTTL,
			"auth.access_ttl/refresh_ttl",
			"access_ttl must be > 0 and shorter than refresh_ttl",
		)
		req(
			(c.Auth.BootstrapEmail == "") == (c.Auth.BootstrapPassword == ""),
			"auth.bootstrap_email/bootstrap_password",
			"set both or neither",
		)
	}
	if needs&NeedHTTP != 0 {
		req(c.HTTP.Addr != "", "http.addr", "required")
		req(c.HTTP.MaxUploadBytes > 0, "http.max_upload_bytes", "must be > 0")
		req(
			c.HTTP.ShutdownDelay >= 0 && c.HTTP.ShutdownTimeout > 0,
			"http.shutdown_delay/shutdown_timeout",
			"delay must not be negative, timeout must be > 0",
		)
	}
	return errors.Join(errs...)
}

func validURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// PublicS3Endpoint returns the endpoint to use in presigned URLs.
func (c *Config) PublicS3Endpoint() (string, bool) {
	if strings.TrimSpace(c.S3.PublicEndpoint) == "" {
		return c.S3.Endpoint, c.S3.UseSSL
	}
	return c.S3.PublicEndpoint, c.S3.PublicUseSSL
}
