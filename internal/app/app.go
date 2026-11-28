// Package app is the composition root: it opens the backends a command needs and wires the
// services together. Every component receives its dependencies explicitly (Deps structs and
// functional options); there are no globals and no DI framework.
package app

import (
	"context"
	"fmt"
	"io/fs"
	"net/url"
	"slices"
	"time"

	"go.uber.org/zap"

	"github.com/perryprojects/qdrant-prototype/internal/auth"
	"github.com/perryprojects/qdrant-prototype/internal/config"
	"github.com/perryprojects/qdrant-prototype/internal/infra/embedding"
	"github.com/perryprojects/qdrant-prototype/internal/infra/postgres"
	"github.com/perryprojects/qdrant-prototype/internal/infra/qdrant"
	"github.com/perryprojects/qdrant-prototype/internal/infra/rabbitmq"
	"github.com/perryprojects/qdrant-prototype/internal/infra/s3"
	"github.com/perryprojects/qdrant-prototype/internal/infra/translate"
	"github.com/perryprojects/qdrant-prototype/internal/service"
	"github.com/perryprojects/qdrant-prototype/internal/transport/rest"
	"github.com/perryprojects/qdrant-prototype/internal/worker"
)

const (
	defaultWaitTimeout  = 90 * time.Second // how long a backend may take to come up
	embedderWaitTimeout = 5 * time.Minute  // the sidecar loads the model first, so it gets longer
	retryBackoffFactor  = 2
	maxRetryDelay       = 8 * time.Second
)

// Container holds the opened backends. Fields are nil unless the matching Option was given.
type Container struct {
	Config *config.Config
	Log    *zap.SugaredLogger

	Store    *postgres.Store
	Blobs    *s3.Store
	Embedder *embedding.Client
	// Translator translates search queries to English; nil unless translate.url is set (only with WithEmbedder).
	Translator service.QueryTranslator
	Vectors    *qdrant.Client
	Publisher  *rabbitmq.Publisher

	// Model and Dim are what the embedding sidecar reported at startup (only with WithEmbedder).
	Model string
	Dim   int

	closers []func()
}

type plan struct {
	postgres, blobs, embedder, publisher bool
	waitTimeout                          time.Duration
}

// Option selects which backends New connects to.
type Option func(*plan)

// WithPostgres connects to Postgres. The schema is managed by Atlas (see db/), never by the application,
// so any number of replicas can start without racing on migrations.
func WithPostgres() Option { return func(p *plan) { p.postgres = true } }

// WithBlobStore connects to S3 and makes sure the bucket exists.
func WithBlobStore() Option { return func(p *plan) { p.blobs = true } }

// WithEmbedder connects to the embedding sidecar, learns the model from it and makes sure the Qdrant
// collection exists with matching parameters.
func WithEmbedder() Option { return func(p *plan) { p.embedder = true } }

// WithPublisher connects to RabbitMQ for publishing indexing jobs.
func WithPublisher() Option { return func(p *plan) { p.publisher = true } }

// WithWaitTimeout sets how long to wait for each backend to become ready (default 90s; the
// embedding sidecar gets at least 5 minutes because loading the models can be slow).
func WithWaitTimeout(d time.Duration) Option { return func(p *plan) { p.waitTimeout = d } }

// New connects to the selected backends. Backends start in arbitrary order under docker compose, so
// each is retried with backoff before giving up.
func New(ctx context.Context, cfg *config.Config, log *zap.SugaredLogger, opts ...Option) (*Container, error) {
	p := plan{waitTimeout: defaultWaitTimeout}
	for _, o := range opts {
		o(&p)
	}
	c := &Container{Config: cfg, Log: log}
	fail := func(err error) (*Container, error) {
		c.Close()
		return nil, err
	}

	if p.postgres {
		err := retry(ctx, log, "postgres", p.waitTimeout, func(ctx context.Context) error {
			var err error
			c.Store, err = postgres.Open(ctx, cfg.Postgres.URL, postgres.Deps{Log: log},
				postgres.WithMaxOpenConns(cfg.Postgres.MaxOpenConns),
				postgres.WithMaxIdleConns(cfg.Postgres.MaxIdleConns),
				postgres.WithConnMaxLifetime(cfg.Postgres.ConnMaxLifetime),
				postgres.WithSlowQueryThreshold(cfg.Postgres.SlowQueryThreshold),
			)
			return err
		})
		if err != nil {
			return fail(err)
		}
		c.closers = append(c.closers, func() { _ = c.Store.Close() })
	}

	if p.blobs {
		pubEndpoint, pubSSL := cfg.PublicS3Endpoint()
		var err error
		c.Blobs, err = s3.New(
			cfg.S3.Endpoint,
			cfg.S3.Bucket,
			s3.Credentials{AccessKey: cfg.S3.AccessKey, SecretKey: cfg.S3.SecretKey},
			s3.WithRegion(cfg.S3.Region),
			s3.WithSSL(cfg.S3.UseSSL),
			s3.WithPublicEndpoint(pubEndpoint, pubSSL),
		)
		if err != nil {
			return fail(err)
		}
		if err = retry(ctx, log, "s3", p.waitTimeout, c.Blobs.EnsureBucket); err != nil {
			return fail(err)
		}
	}

	if p.embedder {
		var err error
		if c.Embedder, err = embedding.New(cfg.Embedder.Addr); err != nil {
			return fail(err)
		}
		c.closers = append(c.closers, func() { _ = c.Embedder.Close() })
		err = retry(ctx, log, "embedder", max(p.waitTimeout, embedderWaitTimeout), func(ctx context.Context) error {
			info, infoErr := c.Embedder.Info(ctx)
			c.Model, c.Dim = info.Model, info.Dim
			return infoErr
		})
		if err != nil {
			return fail(err)
		}
		c.Translator = newTranslator(cfg.Translate, log)
		c.Vectors = qdrant.New(cfg.Qdrant.URL, cfg.Qdrant.Collection, qdrant.WithAPIKey(cfg.Qdrant.APIKey))
		if err = retry(
			ctx,
			log,
			"qdrant",
			p.waitTimeout,
			func(ctx context.Context) error { return c.Vectors.EnsureCollection(ctx, c.Dim) },
		); err != nil {
			return fail(err)
		}
		log.Infow("embedding backend ready", "model", c.Model, "dim", c.Dim, "collection", cfg.Qdrant.Collection)
	}

	if p.publisher {
		err := retry(ctx, log, "rabbitmq", p.waitTimeout, func(context.Context) error {
			var err error
			c.Publisher, err = rabbitmq.NewPublisher(cfg.RabbitMQ.URL, rabbitmq.Deps{Log: log})
			return err
		})
		if err != nil {
			return fail(err)
		}
		c.closers = append(c.closers, func() { _ = c.Publisher.Close() })
	}
	return c, nil
}

// Close releases all backends (in reverse order of opening).
func (c *Container) Close() {
	for _, v := range slices.Backward(c.closers) {
		v()
	}
	c.closers = nil
}

func retry(
	ctx context.Context,
	log *zap.SugaredLogger,
	what string,
	timeout time.Duration,
	fn func(context.Context) error,
) error {
	deadline := time.Now().Add(timeout)
	delay := time.Second
	for {
		err := fn(ctx)
		if err == nil {
			return nil
		}
		if time.Now().Add(delay).After(deadline) || ctx.Err() != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		log.Warnw("waiting for dependency", "what", what, "err", err, "retry_in", delay.String())
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return ctx.Err()
		}
		delay = min(delay*retryBackoffFactor, maxRetryDelay)
	}
}

// ---- service graph ----

func (c *Container) issuer() (*auth.Issuer, error) {
	a := c.Config.Auth
	return auth.NewIssuer(
		[]byte(a.JWTSecret),
		auth.WithIssuer(a.Issuer),
		auth.WithAudience(a.Audience),
		auth.WithAccessTTL(a.AccessTTL),
	)
}

// Auth builds the authentication service (needs WithPostgres).
func (c *Container) Auth() (*auth.Service, error) {
	issuer, err := c.issuer()
	if err != nil {
		return nil, err
	}
	return auth.NewService(auth.Deps{
		Users: c.Store.Users(), Tokens: c.Store.RefreshTokens(), Hasher: auth.NewArgon2id(), Issuer: issuer, Log: c.Log,
	}, auth.WithRefreshTTL(c.Config.Auth.RefreshTTL))
}

// newTranslator creates the query translator, or returns nil (no translation) when translate.url is empty.
func newTranslator(cfg config.Translate, log *zap.SugaredLogger) service.QueryTranslator {
	if cfg.URL == "" {
		return nil
	}
	log.Infow("query translation on", "url", cfg.URL)
	return translate.New(cfg.URL, cfg.Timeout)
}

// Images builds the image use cases (needs WithPostgres, WithBlobStore, WithPublisher).
func (c *Container) Images() *service.Images {
	return service.NewImages(service.ImageDeps{Repo: c.Store.Images(), Blobs: c.Blobs, Queue: c.Publisher, Log: c.Log},
		service.WithPresignTTL(c.Config.S3.PresignTTL), service.WithMaxUpload(c.Config.HTTP.MaxUploadBytes))
}

// Search builds the search use case (needs WithPostgres, WithBlobStore, WithEmbedder).
func (c *Container) Search() *service.Search {
	return service.NewSearch(service.SearchDeps{
		Embedder: c.Embedder, Vectors: c.Vectors, Images: c.Store.Images(), Blobs: c.Blobs, Log: c.Log, Model: c.Model,
		Translator: c.Translator,
	},
		service.WithSearchPresignTTL(c.Config.S3.PresignTTL),
		service.WithMinScore(float32(c.Config.Search.MinScore)),
		service.WithRelativeScore(float32(c.Config.Search.RelativeScore)),
		service.WithQueryCache(c.Config.Search.CacheSize),
	)
}

// Admin builds the operator use cases (needs WithPostgres, WithPublisher).
func (c *Container) Admin() *service.Admin {
	return &service.Admin{Repo: c.Store.Images(), Queue: c.Publisher}
}

// Indexer builds the batch indexer for the worker (needs WithPostgres, WithBlobStore, WithEmbedder).
func (c *Container) Indexer() *worker.Indexer {
	return worker.New(
		worker.Deps{Repo: c.Store.Images(), Blobs: c.Blobs, Embedder: c.Embedder, Vectors: c.Vectors, Log: c.Log},
		c.Model,
		worker.WithMaxAttempts(c.Config.Worker.MaxAttempts),
	)
}

// RESTServer builds the HTTP server with all use cases (needs every backend).
func (c *Container) RESTServer(frontend fs.FS) (*rest.Server, error) {
	authSvc, err := c.Auth()
	if err != nil {
		return nil, err
	}
	issuer, err := c.issuer()
	if err != nil {
		return nil, err
	}
	cfg := c.Config
	opts := []rest.Option{
		rest.WithMaxUpload(cfg.HTTP.MaxUploadBytes),
		rest.WithSecureCookies(cfg.Auth.CookieSecure),
		rest.WithLoginRateLimit(cfg.Auth.LoginRatePerMin),
		rest.WithTrustedProxies(cfg.HTTP.TrustedProxies...),
		rest.WithTimeouts(
			cfg.HTTP.ReadHeaderTimeout,
			cfg.HTTP.ReadTimeout,
			cfg.HTTP.WriteTimeout,
			cfg.HTTP.IdleTimeout,
		),
		rest.WithShutdownDelay(cfg.HTTP.ShutdownDelay),
		rest.WithShutdownTimeout(cfg.HTTP.ShutdownTimeout),
		rest.WithImageOrigins(c.imageOrigin()),
	}
	return rest.New(rest.Deps{
		Log: c.Log, Auth: authSvc, Tokens: issuer, Images: c.Images(), Search: c.Search(), Admin: c.Admin(),
		Limiter: c.Store.RateLimits(), Ready: c.Store.Ping, Frontend: frontend,
	}, opts...)
}

// imageOrigin is the origin of the presigned image URLs, for the Content-Security-Policy.
func (c *Container) imageOrigin() string {
	endpoint, ssl := c.Config.PublicS3Endpoint()
	scheme := "http"
	if ssl {
		scheme = "https"
	}
	u := url.URL{Scheme: scheme, Host: endpoint}
	return u.String()
}
