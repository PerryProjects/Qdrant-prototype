package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
)

// Admin implements the operator use cases.
type Admin struct {
	Repo  ImageRepo
	Queue JobQueue
}

// ReindexScope selects which images to enqueue.
type ReindexScope string

const (
	// ScopeUnindexed enqueues pending and failed images.
	ScopeUnindexed ReindexScope = "unindexed"
	// ScopeAll enqueues every image, forced (use after changing the embedding model).
	ScopeAll ReindexScope = "all"
)

// Stats returns the number of images per status.
func (a *Admin) Stats(ctx context.Context) (map[domain.ImageStatus]int, error) {
	return a.Repo.Stats(ctx)
}

const (
	// stuckAfter: a pending image this old has most likely no job (the enqueue after its upload failed).
	stuckAfter = 15 * time.Minute
	// requeueAfter: an image that is still pending this long after it was re-queued is queued again (its job got
	// lost, or the queue is that far behind; a duplicate job is cheap, the worker skips indexed images).
	requeueAfter = time.Hour
	requeueBatch = 500
)

// RequeueStuck queues the pending images whose job never arrived: the database row is written before the job is
// published, so a failed publish (or a lost message) would otherwise leave an image pending for good. It returns
// how many jobs were queued. Several replicas may run it at once; each image is claimed by one of them.
func (a *Admin) RequeueStuck(ctx context.Context) (int, error) {
	now := time.Now()
	ids, err := a.Repo.ClaimStuck(ctx, now.Add(-stuckAfter), now.Add(-requeueAfter), requeueBatch)
	if err != nil {
		return 0, err
	}
	for n, id := range ids {
		if err = a.Queue.EnqueueImage(ctx, id, false); err != nil {
			// Give the rest back, so the next run takes them again instead of waiting requeueAfter.
			return n, errors.Join(err, a.Repo.ReleaseClaim(context.WithoutCancel(ctx), ids[n:]))
		}
	}
	return len(ids), nil
}

// Reindex enqueues one job per image of the scope and returns how many were enqueued. On error it
// returns the number enqueued so far.
func (a *Admin) Reindex(ctx context.Context, scope ReindexScope) (int, error) {
	if scope != ScopeUnindexed && scope != ScopeAll {
		return 0, domain.NewError(domain.KindInvalid, "invalid_scope", `scope must be "unindexed" or "all"`)
	}
	force := scope == ScopeAll
	n := 0
	for id, err := range a.Repo.IDs(ctx, !force) {
		if err != nil {
			return n, err
		}
		if err = a.Queue.EnqueueImage(ctx, id, force); err != nil {
			return n, domain.NewError(domain.KindUnavailable, "queue_unavailable",
				fmt.Sprintf("stopped after enqueueing %d jobs", n)).Wrap(err)
		}
		n++
	}
	return n, nil
}
