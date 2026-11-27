package service

import (
	"context"
	"fmt"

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
		if err := a.Queue.EnqueueImage(ctx, id, force); err != nil {
			return n, domain.NewError(domain.KindUnavailable, "queue_unavailable",
				fmt.Sprintf("stopped after enqueueing %d jobs", n)).Wrap(err)
		}
		n++
	}
	return n, nil
}
