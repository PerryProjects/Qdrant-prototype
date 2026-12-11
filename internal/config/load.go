package config

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/viper"
)

// Load builds the configuration from the defaults, the environment and, unless file is empty, a config file (yaml,
// json or toml, by extension; a file that does not exist is an error). It does not validate; call Validate with the
// needs of the command.
func Load(file string) (*Config, error) {
	v := withDefaults()
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()

	if file != "" {
		v.SetConfigFile(file)
		if err := v.ReadInConfig(); err != nil {
			return nil, fmt.Errorf("config: reading %s: %w", file, err)
		}
	}
	var c Config
	if err := v.UnmarshalExact(&c); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	c.HTTP.TrustedProxies = cleanList(c.HTTP.TrustedProxies)
	if c.Log.Level == "" {
		return nil, errors.New("config: log.level must not be empty")
	}
	return &c, nil
}

// Default returns the built-in defaults alone, without environment or file: the starting point for tests and
// tools that build components directly.
func Default() *Config {
	var c Config
	if err := withDefaults().UnmarshalExact(&c); err != nil {
		panic(err) // the defaults are a constant of this package; a test catches a mismatch
	}
	c.HTTP.TrustedProxies = cleanList(c.HTTP.TrustedProxies)
	return &c
}

func withDefaults() *viper.Viper {
	v := viper.New()
	for k, val := range defaults() {
		v.SetDefault(k, val)
	}
	return v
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
//
//nolint:mnd // this table IS the documentation of the default values; named constants would only hide them.
func defaults() map[string]any {
	return map[string]any{
		"log.level":  "info",
		"log.format": "json",

		"http.addr":                "127.0.0.1:8080",
		"http.read_header_timeout": 10 * time.Second,
		"http.read_timeout":        2 * time.Minute,
		"http.write_timeout":       2 * time.Minute,
		"http.idle_timeout":        2 * time.Minute,
		"http.shutdown_delay":      0 * time.Second,
		"http.shutdown_timeout":    20 * time.Second,
		"http.max_upload_bytes":    int64(25 << 20),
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

		"qdrant.template_collection": "templates",

		"embedder.addr": "localhost:8082",

		"search.min_score":      0.07, // cosine; SigLIP 2 Base. Model dependent, see the README ("Search quality")
		"search.relative_score": 0.7,  // a fraction of the best hit; 0.6 let too much through on a library of 1,000 photos
		// image to image cosine, SigLIP 2 Base: drops the far tail for 0.015 of recall (README, "Result cut-offs")
		"search.similar_min_score": 0.6,
		"search.cache_size":        1000,

		"rabbitmq.url": "",

		"worker.concurrency":  2,
		"worker.batch_size":   8,
		"worker.batch_wait":   100 * time.Millisecond,
		"worker.max_attempts": 5,
		"worker.retry_delay":  30 * time.Second,
	}
}
