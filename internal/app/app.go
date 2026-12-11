// Package app is the composition root: it opens the backends a command needs and wires the
// services together. Every component receives its collaborators in a Deps struct and its settings as its section of
// config.Config (whose defaults are the only ones); there are no globals and no DI framework.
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

// Container holds the opened backends. Fields are nil unless New was asked for them.
type Container struct {
	Config *config.Config
	Log    *zap.SugaredLogger

	Store    *postgres.Store
	Blobs    *s3.Store
	Embedder *embedding.Client
	// Translator translates search queries to English: the sidecar, when it has a translation model (only with
	// NeedEmbedder); nil otherwise.
	Translator service.QueryTranslator
	Vectors    *qdrant.Client
	// TemplateVectors is the collection of the e-mail templates; nil when the sidecar has no document model.
	TemplateVectors *qdrant.Client
	Publisher       *rabbitmq.Publisher

	// Model and Dim are what the embedding sidecar reported at startup (only with NeedEmbedder); DocModel is its
	// multilingual text model for the e-mail templates ("" = none).
	Model    string
	Dim      int
	DocModel string

	closers []func()
}

// New connects to the backends in needs: NeedPostgres (the schema is managed by Atlas, see db/, never by the
// application, so any number of replicas can start without racing on migrations), NeedS3 (also creates the
// bucket), NeedEmbedder (the sidecar; learns the model from it and makes sure the Qdrant collection matches) and
// NeedRabbitMQ (a publisher for indexing jobs). Backends start in arbitrary order under docker compose, so each is
// retried with backoff before giving up: 90 seconds, the sidecar 5 minutes because loading the models can be slow.
func New(ctx context.Context, cfg *config.Config, log *zap.SugaredLogger, needs config.Need) (*Container, error) {
	c := &Container{Config: cfg, Log: log}
	fail := func(err error) (*Container, error) {
		c.Close()
		return nil, err
	}

	if needs&config.NeedPostgres != 0 {
		err := retry(ctx, log, "postgres", defaultWaitTimeout, func(ctx context.Context) error {
			var err error
			c.Store, err = postgres.Open(ctx, cfg.Postgres, postgres.Deps{Log: log})
			return err
		})
		if err != nil {
			return fail(err)
		}
		c.closers = append(c.closers, func() { _ = c.Store.Close() })
	}

	if needs&config.NeedS3 != 0 {
		var err error
		if c.Blobs, err = s3.New(cfg.S3); err != nil {
			return fail(err)
		}
		if err = retry(ctx, log, "s3", defaultWaitTimeout, c.Blobs.EnsureBucket); err != nil {
			return fail(err)
		}
	}

	if needs&config.NeedEmbedder != 0 {
		if err := c.openEmbedder(ctx); err != nil {
			return fail(err)
		}
	}

	if needs&config.NeedRabbitMQ != 0 {
		err := retry(ctx, log, "rabbitmq", defaultWaitTimeout, func(context.Context) error {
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

// openEmbedder connects to the sidecar, learns the model (and whether it translates) from it and makes sure the
// Qdrant collection exists with a matching vector size.
func (c *Container) openEmbedder(ctx context.Context) error {
	cfg, log := c.Config, c.Log
	var err error
	if c.Embedder, err = embedding.New(cfg.Embedder.Addr); err != nil {
		return err
	}
	c.closers = append(c.closers, func() { _ = c.Embedder.Close() })
	var info embedding.Info
	err = retry(ctx, log, "embedder", embedderWaitTimeout, func(ctx context.Context) error {
		var infoErr error
		info, infoErr = c.Embedder.Info(ctx)
		return infoErr
	})
	if err != nil {
		return err
	}
	c.Model, c.Dim = info.Model, info.Dim
	if info.TranslationModel != "" {
		c.Translator = c.Embedder
		log.Infow("query translation on", "model", info.TranslationModel)
	}
	c.Vectors = qdrant.New(cfg.Qdrant)
	ensure := func(ctx context.Context) error { return c.Vectors.EnsureCollection(ctx, c.Dim) }
	if err = retry(ctx, log, "qdrant", defaultWaitTimeout, ensure); err != nil {
		return err
	}
	log.Infow("embedding backend ready", "model", c.Model, "dim", c.Dim, "collection", cfg.Qdrant.Collection)
	if info.DocModel == "" {
		return nil
	}
	tcfg := cfg.Qdrant
	tcfg.Collection = tcfg.TemplateCollection
	c.TemplateVectors, c.DocModel = qdrant.New(tcfg), info.DocModel
	ensureT := func(ctx context.Context) error {
		return c.TemplateVectors.EnsureTemplateCollection(ctx, info.DocDim, c.Dim)
	}
	if err = retry(ctx, log, "qdrant", defaultWaitTimeout, ensureT); err != nil {
		return err
	}
	log.Infow("e-mail templates on", "text_model", info.DocModel, "collection", tcfg.Collection)
	return nil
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

func (c *Container) issuer() (*auth.Issuer, error) { return auth.NewIssuer(c.Config.Auth, nil) }

// Auth builds the authentication service (needs NeedPostgres).
func (c *Container) Auth() (*auth.Service, error) {
	issuer, err := c.issuer()
	if err != nil {
		return nil, err
	}
	return auth.NewService(auth.Deps{
		Users: c.Store.Users(), Tokens: c.Store.RefreshTokens(), Hasher: auth.NewArgon2id(), Issuer: issuer, Log: c.Log,
	}, c.Config.Auth.RefreshTTL)
}

// Images builds the image use cases (needs NeedPostgres, NeedS3, NeedRabbitMQ).
func (c *Container) Images() *service.Images {
	return service.NewImages(service.ImageDeps{Repo: c.Store.Images(), Blobs: c.Blobs, Queue: c.Publisher, Log: c.Log},
		c.Config.S3.PresignTTL, c.Config.HTTP.MaxUploadBytes)
}

// Search builds the search use case (needs NeedPostgres, NeedS3, NeedEmbedder).
func (c *Container) Search() *service.Search {
	return service.NewSearch(service.SearchDeps{
		Embedder: c.Embedder, Vectors: c.Vectors, Images: c.Store.Images(), Blobs: c.Blobs, Log: c.Log, Model: c.Model,
		Translator: c.Translator,
	}, c.Config.Search, c.Config.S3.PresignTTL)
}

// Templates builds the template search (needs NeedPostgres, NeedS3, NeedEmbedder); nil without a document model.
func (c *Container) Templates() *service.Templates {
	if c.TemplateVectors == nil {
		return nil
	}
	return service.NewTemplates(service.TemplateDeps{
		Docs: c.Embedder, DocModel: c.DocModel, Vectors: c.TemplateVectors, Templates: c.Store.Templates(),
		Blobs: c.Blobs, Images: c.Search(), ImageEmbedder: c.Embedder, Log: c.Log,
	}, c.Config.S3.PresignTTL)
}

// TemplateIndexer builds the template indexer (needs NeedPostgres, NeedS3, NeedEmbedder with a document model).
func (c *Container) TemplateIndexer() *service.TemplateIndexer {
	return service.NewTemplateIndexer(service.TemplateIndexerDeps{
		Store: c.Store.Templates(), Blobs: c.Blobs, Docs: c.Embedder, Images: c.Embedder, Vectors: c.TemplateVectors,
		HTTP: service.NewScreenshotClient(), Log: c.Log, TextModel: c.DocModel, ImageModel: c.Model,
	})
}

// TemplateAnalyser builds the duplicate and group analysis (needs NeedPostgres, NeedEmbedder with a document model).
func (c *Container) TemplateAnalyser() *service.TemplateAnalyser {
	return &service.TemplateAnalyser{
		Vectors: c.TemplateVectors, Store: c.Store.Templates(), Log: c.Log, TextModel: c.DocModel,
	}
}

// Admin builds the operator use cases (needs NeedPostgres, NeedRabbitMQ).
func (c *Container) Admin() *service.Admin {
	return &service.Admin{Repo: c.Store.Images(), Queue: c.Publisher}
}

// Indexer builds the batch indexer for the worker (needs NeedPostgres, NeedS3, NeedEmbedder).
func (c *Container) Indexer() *worker.Indexer {
	return worker.New(
		worker.Deps{Repo: c.Store.Images(), Blobs: c.Blobs, Embedder: c.Embedder, Vectors: c.Vectors, Log: c.Log},
		c.Model,
		c.Config.Worker.MaxAttempts,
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
	deps := rest.Deps{
		Log: c.Log, Auth: authSvc, Tokens: issuer, Images: c.Images(), Search: c.Search(), Admin: c.Admin(),
		Limiter: c.Store.RateLimits(), Ready: c.Store.Ping, Frontend: frontend,
	}
	t := c.Templates()
	if t != nil { // a nil *Templates in the interface would not be nil
		deps.Templates = t
	}
	deps.Boards = &service.Boards{Store: c.Store.Boards(), Templates: t, Images: c.Search(), Log: c.Log}
	return rest.New(deps, cfg.HTTP, cfg.Auth, c.imageOrigin())
}

// imageOrigin is the origin of the presigned image URLs, for the Content-Security-Policy.
func (c *Container) imageOrigin() string {
	endpoint, ssl := c.Config.S3.Public()
	scheme := "http"
	if ssl {
		scheme = "https"
	}
	u := url.URL{Scheme: scheme, Host: endpoint}
	return u.String()
}
