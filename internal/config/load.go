package config

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/pflag"
	"github.com/spf13/viper"
)

type loadOptions struct {
	file  string
	flags *pflag.FlagSet
}

// LoadOption configures Load.
type LoadOption func(*loadOptions)

// WithFile reads an additional config file (yaml, json or toml, by extension). An explicitly
// requested file that does not exist is an error.
func WithFile(path string) LoadOption { return func(o *loadOptions) { o.file = path } }

// WithFlags binds command-line flags whose names equal config keys (e.g. --log.level) with the
// highest priority. Only flags the user actually set override other sources.
func WithFlags(fs *pflag.FlagSet) LoadOption { return func(o *loadOptions) { o.flags = fs } }

// Load builds the configuration. It does not validate; call Validate with the needs of the command.
func Load(opts ...LoadOption) (*Config, error) {
	var o loadOptions
	for _, opt := range opts {
		opt(&o)
	}
	v := viper.New()
	for k, val := range defaults() {
		v.SetDefault(k, val)
	}
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()

	if o.file != "" {
		v.SetConfigFile(o.file)
		if err := v.ReadInConfig(); err != nil {
			return nil, fmt.Errorf("config: reading %s: %w", o.file, err)
		}
	}
	if o.flags != nil {
		if err := v.BindPFlags(o.flags); err != nil {
			return nil, fmt.Errorf("config: binding flags: %w", err)
		}
	}
	var c Config
	if err := v.UnmarshalExact(&c); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	c.HTTP.CORSOrigins = cleanList(c.HTTP.CORSOrigins)
	c.HTTP.TrustedProxies = cleanList(c.HTTP.TrustedProxies)
	if c.Log.Level == "" {
		return nil, errors.New("config: log.level must not be empty")
	}
	return &c, nil
}

func cleanList(in []string) []string {
	var out []string
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// defaults lists every key. Viper only maps environment variables to keys it knows, so each
// setting must appear here, which also documents the available options.
func defaults() map[string]any {
	return map[string]any{
		"log.level":  "info",
		"log.format": "json",

		"http.addr":                "127.0.0.1:8080",
		"http.read_header_timeout": 10 * time.Second,
		"http.read_timeout":        2 * time.Minute,
		"http.write_timeout":       2 * time.Minute,
		"http.idle_timeout":        2 * time.Minute,
		"http.shutdown_timeout":    20 * time.Second,
		"http.max_upload_bytes":    int64(25 << 20),
		"http.cors_origins":        []string{},
		"http.trusted_proxies":     []string{},

		"auth.jwt_secret":         "",
		"auth.issuer":             "imgsearch",
		"auth.audience":           "imgsearch-web",
		"auth.access_ttl":         15 * time.Minute,
		"auth.refresh_ttl":        7 * 24 * time.Hour,
		"auth.cookie_secure":      true,
		"auth.login_rate_per_min": 10,
		"auth.bootstrap_email":    "",
		"auth.bootstrap_password": "",

		"postgres.url":                  "",
		"postgres.max_open_conns":       25,
		"postgres.max_idle_conns":       5,
		"postgres.conn_max_lifetime":    30 * time.Minute,
		"postgres.slow_query_threshold": 200 * time.Millisecond,

		"s3.endpoint":        "",
		"s3.public_endpoint": "",
		"s3.public_use_ssl":  false,
		"s3.access_key":      "",
		"s3.secret_key":      "",
		"s3.bucket":          "images",
		"s3.region":          "us-east-1",
		"s3.use_ssl":         false,
		"s3.presign_ttl":     15 * time.Minute,

		"qdrant.url":        "http://localhost:6333",
		"qdrant.api_key":    "",
		"qdrant.collection": "images",

		"embedder.addr": "localhost:8082",

		"rabbitmq.url": "",

		"worker.concurrency":  2,
		"worker.batch_size":   8,
		"worker.batch_wait":   100 * time.Millisecond,
		"worker.max_attempts": 5,
		"worker.retry_delay":  30 * time.Second,

		"search.cache_size": 1024,
		"search.cache_ttl":  10 * time.Minute,
	}
}
