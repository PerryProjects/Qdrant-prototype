// Package indexer implements the worker's job: S3 -> sidecar -> Qdrant -> Postgres status, for a
// batch of images at a time.
package indexer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/google/uuid"
	"github.com/perryprojects/qdrant-prototype/internal/db"
	"github.com/perryprojects/qdrant-prototype/internal/embedding"
	"github.com/perryprojects/qdrant-prototype/internal/qdrant"
	"github.com/perryprojects/qdrant-prototype/internal/queue"
	"github.com/perryprojects/qdrant-prototype/internal/storage"
)

// Dependencies, as interfaces so the worker logic is unit-testable.
type (
	Repo interface {
		GetMany(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]db.Image, error)
		MarkIndexed(ctx context.Context, id uuid.UUID, model string) error
		MarkFailed(ctx context.Context, id uuid.UUID, msg string) error
	}
	Blobs interface {
		Get(ctx context.Context, key string, maxBytes int64) ([]byte, error)
	}
	Embedder interface {
		EmbedImages(ctx context.Context, images [][]byte) (embedding.Batch, error)
	}
	Vectors interface {
		UpsertBatch(ctx context.Context, points []qdrant.Point) error
	}
)

const (
	maxImageBytes        = 50 << 20
	defaultFetchParallel = 4
)

type Indexer struct {
	Repo        Repo
	Blobs       Blobs
	Embedder    Embedder
	Vectors     Vectors
	Model       string // model the sidecar reported at startup
	MaxAttempts int
	// FetchParallel bounds concurrent S3 downloads within a batch (default 4).
	FetchParallel int
}

var errSkip = errors.New("already indexed with current model")

type permanentError struct{ error }

func (p permanentError) Unwrap() error { return p.error }

func isPermanent(err error) bool {
	var p permanentError
	return errors.As(err, &p) || errors.Is(err, embedding.ErrInvalidInput) || errors.Is(err, storage.ErrNotFound)
}

// slot tracks one queue item through the pipeline. err == nil && !done means "still in progress".
type slot struct {
	item queue.Item
	id   uuid.UUID
	img  db.Image
	data []byte
	vec  []float32
	err  error
	done bool // finished without error (indexed, skipped or duplicate)
}

func (s *slot) fail(err error) { s.err = err }
func (s *slot) active() bool   { return s.err == nil && !s.done }

// HandleBatch is a queue.BatchHandler. The expensive steps are shared by the whole batch: one
// database query, one sidecar call and one Qdrant request.
func (ix *Indexer) HandleBatch(ctx context.Context, items []queue.Item) []queue.Outcome {
	slots := make([]*slot, len(items))
	for i, it := range items {
		slots[i] = &slot{item: it}
	}

	// 1. Parse IDs; a job that appears twice in one batch is processed once.
	seen := map[uuid.UUID]bool{}
	var ids []uuid.UUID
	for _, s := range slots {
		id, err := uuid.Parse(s.item.Job.ImageID)
		switch {
		case err != nil:
			s.fail(permanentError{fmt.Errorf("invalid image id %q", s.item.Job.ImageID)})
		case seen[id]:
			s.done = true // the first occurrence does the work
		default:
			seen[id] = true
			s.id = id
			ids = append(ids, id)
		}
	}

	// 2. Load rows in one query; decide what needs work.
	var rows map[uuid.UUID]db.Image
	if len(ids) > 0 {
		var err error
		if rows, err = ix.Repo.GetMany(ctx, ids); err != nil {
			for _, s := range slots {
				if s.active() {
					s.fail(fmt.Errorf("loading rows: %w", err))
				}
			}
		}
	}
	for _, s := range slots {
		if !s.active() {
			continue
		}
		img, ok := rows[s.id]
		switch {
		case !ok:
			s.fail(permanentError{fmt.Errorf("image %s not in database", s.id)})
		case !s.item.Job.Force && img.Status == db.StatusIndexed && img.Model == ix.Model:
			s.fail(errSkip)
		default:
			s.img = img
		}
	}

	// 3. Download the originals concurrently.
	ix.fetch(ctx, slots)

	// 4. One sidecar call for everything that was fetched.
	ix.embed(ctx, slots)

	// 5. One Qdrant request, then the status updates.
	ix.store(ctx, slots)

	out := make([]queue.Outcome, len(slots))
	var indexed int
	for i, s := range slots {
		out[i] = ix.outcome(ctx, s)
		if s.done && s.err == nil && len(s.vec) > 0 {
			indexed++
		}
	}
	slog.Info("batch processed", "jobs", len(items), "indexed", indexed)
	return out
}

func (ix *Indexer) fetch(ctx context.Context, slots []*slot) {
	par := ix.FetchParallel
	if par < 1 {
		par = defaultFetchParallel
	}
	sem := make(chan struct{}, par)
	var wg sync.WaitGroup
	for _, s := range slots {
		if !s.active() {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			data, err := ix.Blobs.Get(ctx, s.img.S3Key, maxImageBytes)
			if err != nil {
				s.fail(err)
				return
			}
			s.data = data
		}()
	}
	wg.Wait()
}

func (ix *Indexer) embed(ctx context.Context, slots []*slot) {
	var work []*slot
	var images [][]byte
	for _, s := range slots {
		if s.active() {
			work = append(work, s)
			images = append(images, s.data)
		}
	}
	if len(work) == 0 {
		return
	}
	batch, err := ix.Embedder.EmbedImages(ctx, images)
	if err != nil {
		for _, s := range work { // whole call failed: transient (or permanent if the sidecar says so)
			s.fail(err)
		}
		return
	}
	if batch.Model != ix.Model {
		// The sidecar was swapped under us. Writing these vectors would mix models in one collection.
		err := fmt.Errorf("sidecar now serves model %q but the worker was started for %q; restart the worker", batch.Model, ix.Model)
		for _, s := range work {
			s.fail(err)
		}
		return
	}
	for i, s := range work {
		if it := batch.Items[i]; it.Err != nil {
			s.fail(it.Err) // only this image is bad
		} else {
			s.vec = it.Embedding
			s.data = nil // free memory early
		}
	}
}

func (ix *Indexer) store(ctx context.Context, slots []*slot) {
	var work []*slot
	var points []qdrant.Point
	for _, s := range slots {
		if s.active() {
			work = append(work, s)
			points = append(points, qdrant.Point{ID: s.id.String(), Vector: s.vec, Model: ix.Model})
		}
	}
	if len(work) == 0 {
		return
	}
	if err := ix.Vectors.UpsertBatch(ctx, points); err != nil {
		for _, s := range work {
			s.fail(err)
		}
		return
	}
	for _, s := range work {
		if err := ix.Repo.MarkIndexed(ctx, s.id, ix.Model); err != nil {
			s.fail(fmt.Errorf("marking indexed: %w", err))
			continue
		}
		s.done = true
	}
}

func (ix *Indexer) outcome(ctx context.Context, s *slot) queue.Outcome {
	log := slog.With("image_id", s.item.Job.ImageID, "attempt", s.item.Attempt)
	err := s.err
	switch {
	case err == nil:
		log.Info("indexed")
		return queue.Done
	case errors.Is(err, errSkip):
		log.Info("skipped", "reason", err.Error())
		return queue.Done
	case isPermanent(err):
		log.Error("permanent failure", "err", err)
		ix.recordFailure(ctx, s.item.Job.ImageID, err)
		return queue.Dead
	case s.item.Attempt >= ix.MaxAttempts:
		log.Error("giving up after max attempts", "err", err)
		ix.recordFailure(ctx, s.item.Job.ImageID, fmt.Errorf("giving up after %d attempts: %w", s.item.Attempt, err))
		return queue.Dead
	default:
		log.Warn("transient failure, will retry", "err", err)
		return queue.Retry
	}
}

func (ix *Indexer) recordFailure(ctx context.Context, imageID string, cause error) {
	id, err := uuid.Parse(imageID)
	if err != nil {
		return
	}
	// Don't let a cancelled shutdown context lose the status update.
	if err := ix.Repo.MarkFailed(context.WithoutCancel(ctx), id, cause.Error()); err != nil {
		slog.Error("could not record failure", "image_id", imageID, "err", err)
	}
}
