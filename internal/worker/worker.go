// Package worker implements the indexing job: S3 -> sidecar -> Qdrant -> status in Postgres, for a
// batch of images at a time.
package worker

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/infra/embedding"
	"github.com/perryprojects/qdrant-prototype/internal/infra/postgres"
	"github.com/perryprojects/qdrant-prototype/internal/infra/qdrant"
	"github.com/perryprojects/qdrant-prototype/internal/infra/rabbitmq"
	"github.com/perryprojects/qdrant-prototype/internal/infra/s3"
)

type (
	// Repo is the image metadata store.
	Repo interface {
		GetMany(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]domain.Image, error)
		MarkIndexed(ctx context.Context, ids []uuid.UUID, model string) error
		MarkFailed(ctx context.Context, id uuid.UUID, msg string) error
	}
	// Blobs reads the image bytes.
	Blobs interface {
		Get(ctx context.Context, key string, maxBytes int64) ([]byte, error)
	}
	// Embedder turns images into vectors.
	Embedder interface {
		EmbedImages(ctx context.Context, images [][]byte) (embedding.Batch, error)
	}
	// Vectors stores the vectors.
	Vectors interface {
		UpsertBatch(ctx context.Context, points []qdrant.Point) error
	}
)

// Deps are the Indexer's dependencies.
type Deps struct {
	Repo     Repo
	Blobs    Blobs
	Embedder Embedder
	Vectors  Vectors
	Log      *zap.SugaredLogger
}

const (
	defaultMaxAttempts   = 5
	defaultFetchParallel = 4
	maxImageBytes        = 50 << 20
)

// Indexer processes batches of indexing jobs.
type Indexer struct {
	Deps

	model         string
	maxAttempts   int
	fetchParallel int
}

// Option configures New.
type Option func(*Indexer)

// WithMaxAttempts sets how often a job is tried before it is given up (default 5).
func WithMaxAttempts(n int) Option { return func(ix *Indexer) { ix.maxAttempts = n } }

// WithFetchParallel bounds concurrent S3 downloads within a batch (default 4).
func WithFetchParallel(n int) Option { return func(ix *Indexer) { ix.fetchParallel = n } }

// New creates an Indexer for vectors of the given model (as reported by the sidecar at startup).
func New(deps Deps, model string, opts ...Option) *Indexer {
	ix := &Indexer{Deps: deps, model: model, maxAttempts: defaultMaxAttempts, fetchParallel: defaultFetchParallel}
	for _, o := range opts {
		o(ix)
	}
	return ix
}

var errSkip = errors.New("already indexed with current model")

type permanentError struct{ error }

func (p permanentError) Unwrap() error { return p.error }

// errModelChanged: the sidecar now serves another model than the one this worker was started for.
var errModelChanged = errors.New("sidecar model changed")

// isOutage reports whether a dependency is down or changed underneath the worker. Such jobs wait and are
// retried without using up attempts: the job is fine, so it must not end up as "failed".
func isOutage(err error) bool {
	return errors.Is(err, embedding.ErrUnavailable) || errors.Is(err, qdrant.ErrUnavailable) ||
		errors.Is(err, s3.ErrUnavailable) || errors.Is(err, postgres.ErrUnavailable) ||
		errors.Is(err, errModelChanged)
}

func isPermanent(err error) bool {
	return errors.Is(err, embedding.ErrInvalidInput) || errors.Is(err, s3.ErrNotFound) ||
		errors.As(err, new(permanentError))
}

// slot tracks one queue item through the pipeline. err == nil && !done means "still in progress".
type slot struct {
	item rabbitmq.Item
	id   uuid.UUID
	img  domain.Image
	data []byte
	vec  []float32
	err  error
	done bool // finished without error (indexed, skipped or duplicate)
}

func (s *slot) fail(err error) { s.err = err }
func (s *slot) active() bool   { return s.err == nil && !s.done }

// HandleBatch is a rabbitmq.BatchHandler. The expensive steps are shared by the whole batch: one
// database query, one sidecar call, one Qdrant request and one status update.
func (ix *Indexer) HandleBatch(ctx context.Context, items []rabbitmq.Item) []rabbitmq.Outcome {
	slots := make([]*slot, len(items))
	for i, it := range items {
		slots[i] = &slot{item: it}
	}

	ix.load(ctx, slots)  // 1.+2. parse IDs, load rows in one query, decide what needs work
	ix.fetch(ctx, slots) // 3. download the originals concurrently
	ix.embed(ctx, slots) // 4. one sidecar call for everything that was fetched
	ix.store(ctx, slots) // 5. one Qdrant request, one status update

	out := make([]rabbitmq.Outcome, len(slots))
	var indexed int
	for i, s := range slots {
		out[i] = ix.outcome(ctx, s)
		if s.done && s.err == nil && len(s.vec) > 0 {
			indexed++
		}
	}
	ix.Log.Infow("batch processed", "jobs", len(items), "indexed", indexed)
	return out
}

// parseIDs validates the job IDs; a job that appears twice in one batch is processed once. The first
// occurrence does the work and takes over a Force flag of any later one (an upload job and an admin
// "reindex all" job can meet in one batch), otherwise the forced re-index would be acknowledged unseen.
func parseIDs(slots []*slot) []uuid.UUID {
	first := map[uuid.UUID]*slot{}
	var ids []uuid.UUID
	for _, s := range slots {
		id, err := uuid.Parse(s.item.Job.ImageID)
		switch {
		case err != nil:
			s.fail(permanentError{fmt.Errorf("invalid image id %q", s.item.Job.ImageID)})
		case first[id] != nil:
			first[id].item.Job.Force = first[id].item.Job.Force || s.item.Job.Force
			s.done = true
		default:
			first[id] = s
			s.id = id
			ids = append(ids, id)
		}
	}
	return ids
}

// load fetches all rows in one query and decides which jobs still need work.
func (ix *Indexer) load(ctx context.Context, slots []*slot) {
	ids := parseIDs(slots)
	var rows map[uuid.UUID]domain.Image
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
		case !s.item.Job.Force && img.Status == domain.StatusIndexed && img.Model == ix.model:
			s.fail(errSkip)
		default:
			s.img = img
		}
	}
}

func (ix *Indexer) fetch(ctx context.Context, slots []*slot) {
	sem := make(chan struct{}, max(ix.fetchParallel, 1))
	var wg sync.WaitGroup
	for _, s := range slots {
		if !s.active() {
			continue
		}
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			data, err := ix.Blobs.Get(ctx, s.img.S3Key, maxImageBytes)
			if err != nil {
				s.fail(err)
				return
			}
			s.data = data
		})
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
	if errors.Is(err, embedding.ErrInvalidInput) && len(work) > 1 {
		// The request as a whole was refused (the sidecar's limits changed, or the request grew too big). That
		// says nothing about the images: send them one by one, so only an image the sidecar refuses on its own
		// is recorded as bad.
		for _, s := range work {
			one, oneErr := ix.Embedder.EmbedImages(ctx, [][]byte{s.data})
			ix.applyEmbeddings([]*slot{s}, one, oneErr)
		}
		return
	}
	ix.applyEmbeddings(work, batch, err)
}

// applyEmbeddings records the sidecar's answer for the slots in work (in order).
func (ix *Indexer) applyEmbeddings(work []*slot, batch embedding.Batch, err error) {
	if err != nil {
		for _, s := range work { // whole call failed: transient (or permanent if the sidecar says so)
			s.fail(err)
		}
		return
	}
	if batch.Model != ix.model {
		// The sidecar was swapped under us. Writing these vectors would mix models in one collection.
		swapped := fmt.Errorf(
			"%w: it now serves %q but the worker was started for %q; restart the worker",
			errModelChanged,
			batch.Model,
			ix.model,
		)
		for _, s := range work {
			s.fail(swapped)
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
	var ids []uuid.UUID
	for _, s := range slots {
		if s.active() {
			work = append(work, s)
			ids = append(ids, s.id)
			points = append(points, qdrant.Point{ID: s.id.String(), Vector: s.vec, Model: ix.model})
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
	// The upsert is idempotent (point ID = image ID), so if this status update fails the retry is harmless.
	if err := ix.Repo.MarkIndexed(ctx, ids, ix.model); err != nil {
		for _, s := range work {
			s.fail(fmt.Errorf("marking indexed: %w", err))
		}
		return
	}
	for _, s := range work {
		s.done = true
	}
}

func (ix *Indexer) outcome(ctx context.Context, s *slot) rabbitmq.Outcome {
	log := ix.Log.With("image_id", s.item.Job.ImageID, "attempt", s.item.Attempt)
	err := s.err
	switch {
	case err == nil:
		log.Debug("indexed")
		return rabbitmq.Done
	case errors.Is(err, errSkip):
		log.Debugw("skipped", "reason", err.Error())
		return rabbitmq.Done
	case isPermanent(err):
		log.Errorw("permanent failure", "err", err)
		ix.recordFailure(ctx, s.item.Job.ImageID, permanentMessage(err))
		return rabbitmq.Dead
	case isOutage(err):
		log.Warnw("dependency unavailable, deferring without using an attempt", "err", err)
		return rabbitmq.Defer
	case s.item.Attempt >= ix.maxAttempts:
		log.Errorw("giving up after max attempts", "err", err)
		ix.recordFailure(
			ctx,
			s.item.Job.ImageID,
			fmt.Sprintf("indexing failed after %d attempts; see the worker log", s.item.Attempt),
		)
		return rabbitmq.Dead
	default:
		log.Warnw("transient failure, will retry", "err", err)
		return rabbitmq.Retry
	}
}

// permanentMessage is what users see for an image that can never be indexed. The stored text is shown by
// the API to every signed-in user, so it must not contain internal detail such as hosts or keys; the full
// error goes to the log. The sidecar's own "invalid input" text (undecodable image) is safe to show.
func permanentMessage(err error) string {
	switch {
	case errors.Is(err, embedding.ErrInvalidInput):
		return err.Error()
	case errors.Is(err, s3.ErrNotFound):
		return "the uploaded file is missing from storage"
	default:
		return "the image could not be indexed"
	}
}

func (ix *Indexer) recordFailure(ctx context.Context, imageID string, message string) {
	id, err := uuid.Parse(imageID)
	if err != nil {
		return
	}
	// Don't let a cancelled shutdown context lose the status update.
	if err = ix.Repo.MarkFailed(context.WithoutCancel(ctx), id, message); err != nil {
		ix.Log.Errorw("could not record failure", "image_id", imageID, "err", err)
	}
}
