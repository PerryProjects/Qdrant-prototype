// Package app holds the startup wiring shared by the binaries.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/perryprojects/qdrant-prototype/internal/config"
	"github.com/perryprojects/qdrant-prototype/internal/db"
	"github.com/perryprojects/qdrant-prototype/internal/embedding"
	"github.com/perryprojects/qdrant-prototype/internal/qdrant"
	"github.com/perryprojects/qdrant-prototype/internal/storage"
)

func InitLogging() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
}

type Deps struct {
	Cfg      *config.Config
	DB       *db.DB
	Store    *storage.Store
	Embedder *embedding.Client
	Qdrant   *qdrant.Client
	// Model and Dim are what the embedding sidecar reported at startup.
	Model string
	Dim   int
}

// retry runs fn until it succeeds or the timeout expires; dependencies start in arbitrary order
// under docker compose, so a short wait-for-ready is more robust than crashing immediately.
func retry(ctx context.Context, what string, timeout time.Duration, fn func(context.Context) error) error {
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
		slog.Warn("waiting for dependency", "what", what, "err", err, "retry_in", delay.String())
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return ctx.Err()
		}
		if delay < 8*time.Second {
			delay *= 2
		}
	}
}

// Connect opens all backends, runs migrations, learns the model from the sidecar and makes sure the
// bucket and the Qdrant collection exist with matching parameters.
func Connect(ctx context.Context, cfg *config.Config) (*Deps, error) {
	d := &Deps{Cfg: cfg}
	const wait = 90 * time.Second

	if err := retry(ctx, "postgres", wait, func(ctx context.Context) (err error) {
		d.DB, err = db.Connect(ctx, cfg.DatabaseURL)
		return err
	}); err != nil {
		return nil, err
	}
	if err := d.DB.Migrate(ctx); err != nil {
		return nil, err
	}

	var err error
	if d.Store, err = storage.New(storage.Options{
		Endpoint: cfg.S3Endpoint, PublicEndpoint: cfg.S3PublicEndpoint, AccessKey: cfg.S3AccessKey,
		SecretKey: cfg.S3SecretKey, Bucket: cfg.S3Bucket, Region: cfg.S3Region,
		UseSSL: cfg.S3UseSSL, PublicUseSSL: cfg.S3PublicUseSSL,
	}); err != nil {
		return nil, err
	}
	if err := retry(ctx, "s3", wait, d.Store.EnsureBucket); err != nil {
		return nil, err
	}

	if d.Embedder, err = embedding.New(cfg.EmbedderAddr); err != nil {
		return nil, err
	}
	if err := retry(ctx, "embedder", 5*time.Minute, func(ctx context.Context) error { // model loading can be slow
		info, err := d.Embedder.Info(ctx)
		d.Model, d.Dim = info.Model, info.Dim
		return err
	}); err != nil {
		return nil, err
	}

	d.Qdrant = qdrant.New(cfg.QdrantURL, cfg.QdrantCollection, cfg.QdrantAPIKey)
	if err := retry(ctx, "qdrant", wait, func(ctx context.Context) error { return d.Qdrant.EnsureCollection(ctx, d.Dim) }); err != nil {
		return nil, err
	}
	slog.Info("backends ready", "model", d.Model, "dim", d.Dim, "collection", cfg.QdrantCollection)
	return d, nil
}
