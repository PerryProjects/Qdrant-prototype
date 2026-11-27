// Package indexer implements the worker's job: S3 -> sidecar -> Qdrant -> Postgres status.
package indexer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/perryprojects/qdrant-prototype/internal/db"
	"github.com/perryprojects/qdrant-prototype/internal/embedding"
	"github.com/perryprojects/qdrant-prototype/internal/queue"
	"github.com/perryprojects/qdrant-prototype/internal/storage"
)

// Dependencies, as interfaces so the worker logic is unit-testable.
type (
	Repo interface {
		Get(ctx context.Context, id uuid.UUID) (db.Image, error)
		MarkIndexed(ctx context.Context, id uuid.UUID, model string) error
		MarkFailed(ctx context.Context, id uuid.UUID, msg string) error
	}
	Blobs interface {
		Get(ctx context.Context, key string, maxBytes int64) ([]byte, error)
	}
	Embedder interface {
		EmbedImage(ctx context.Context, image []byte) (embedding.Result, error)
	}
	Vectors interface {
		Upsert(ctx context.Context, imageID string, vector []float32, model string) error
	}
)

const maxImageBytes = 50 << 20

type Indexer struct {
	Repo        Repo
	Blobs       Blobs
	Embedder    Embedder
	Vectors     Vectors
	Model       string // model the sidecar reported at startup
	MaxAttempts int
}

// Handle is a queue.Handler.
func (ix *Indexer) Handle(ctx context.Context, job queue.Job, attempt int) queue.Outcome {
	log := slog.With("image_id", job.ImageID, "attempt", attempt)
	err := ix.process(ctx, job)
	switch {
	case err == nil:
		log.Info("indexed")
		return queue.Done
	case errors.Is(err, errSkip):
		log.Info("skipped", "reason", err.Error())
		return queue.Done
	case isPermanent(err):
		log.Error("permanent failure", "err", err)
		ix.fail(ctx, job.ImageID, err)
		return queue.Dead
	case attempt >= ix.MaxAttempts:
		log.Error("giving up after max attempts", "err", err)
		ix.fail(ctx, job.ImageID, fmt.Errorf("giving up after %d attempts: %w", attempt, err))
		return queue.Dead
	default:
		log.Warn("transient failure, will retry", "err", err)
		return queue.Retry
	}
}

var errSkip = errors.New("already indexed with current model")

type permanentError struct{ error }

func (p permanentError) Unwrap() error { return p.error }

func isPermanent(err error) bool {
	var p permanentError
	return errors.As(err, &p) || errors.Is(err, embedding.ErrInvalidInput) || errors.Is(err, storage.ErrNotFound)
}

func (ix *Indexer) fail(ctx context.Context, imageID string, cause error) {
	id, err := uuid.Parse(imageID)
	if err != nil {
		return
	}
	// Don't let a cancelled shutdown context lose the status update.
	if err := ix.Repo.MarkFailed(context.WithoutCancel(ctx), id, cause.Error()); err != nil {
		slog.Error("could not record failure", "image_id", imageID, "err", err)
	}
}

func (ix *Indexer) process(ctx context.Context, job queue.Job) error {
	id, err := uuid.Parse(job.ImageID)
	if err != nil {
		return permanentError{fmt.Errorf("invalid image id %q", job.ImageID)}
	}
	img, err := ix.Repo.Get(ctx, id)
	if errors.Is(err, db.ErrNotFound) {
		return permanentError{fmt.Errorf("image %s not in database", id)}
	}
	if err != nil {
		return err
	}
	if !job.Force && img.Status == db.StatusIndexed && img.Model == ix.Model {
		return errSkip
	}
	data, err := ix.Blobs.Get(ctx, img.S3Key, maxImageBytes)
	if err != nil {
		return err
	}
	res, err := ix.Embedder.EmbedImage(ctx, data)
	if err != nil {
		return err
	}
	if res.Model != ix.Model {
		// The sidecar was swapped under us. Writing this vector would mix models in one collection.
		return fmt.Errorf("sidecar now serves model %q but the worker was started for %q; restart the worker", res.Model, ix.Model)
	}
	if err := ix.Vectors.Upsert(ctx, id.String(), res.Embedding, res.Model); err != nil {
		return err
	}
	return ix.Repo.MarkIndexed(ctx, id, res.Model)
}
