package domain

import "errors"

// Classes of backend failures. The adapters in internal/infra wrap them, so the use cases can tell "wait and
// retry" from "never works" without knowing which backend failed.
var (
	// ErrBackendDown means a backend (database, object store, vector store, sidecar) cannot take the call right
	// now: unreachable, overloaded or timed out. The work itself is fine and should be retried later.
	ErrBackendDown = errors.New("backend unavailable")
	// ErrPermanent means the call can never succeed for this input (an undecodable image, a missing object).
	// Retrying will not help.
	ErrPermanent = errors.New("permanent failure")
)

// ClassError is an adapter's sentinel that keeps its own text and matches a class above with [errors.Is].
func ClassError(text string, class error) error { return classError{text, class} }

type classError struct {
	text  string
	class error
}

func (e classError) Error() string { return e.text }
func (e classError) Unwrap() error { return e.class }

// Embedding is a vector and the model that computed it.
type Embedding struct {
	Model  string
	Vector []float32
}

// EmbeddingBatch holds the embeddings of several inputs in request order.
type EmbeddingBatch struct {
	Model string
	Items []EmbeddingItem
}

// EmbeddingItem is one input of a batch: either its vector or why it cannot be embedded (wraps ErrPermanent).
type EmbeddingItem struct {
	Vector []float32
	Err    error
}

// VectorHit is a match of the vector store; ID is the image ID.
type VectorHit struct {
	ID    string
	Score float32
}

// VectorPoint is the vector of one image, as stored in the vector store.
type VectorPoint struct {
	ID     string
	Vector []float32
	Model  string
	Owner  string // user ID of the image's owner; searches of other users never see the point
}

// VectorScope restricts a vector search to the vectors of one embedding model and one owner (both required).
type VectorScope struct {
	Model string
	Owner string
}

// IndexJob asks the worker to (re-)index one image.
type IndexJob struct {
	ImageID string
	// Force re-embeds even if the image is already indexed with the current model.
	Force bool
}

// QueuedJob is an IndexJob as delivered by the queue; Attempt starts at 1.
type QueuedJob struct {
	Job     IndexJob
	Attempt int
}

// JobOutcome tells the queue what to do with a processed job.
type JobOutcome int

const (
	JobDone  JobOutcome = iota // acknowledge
	JobRetry                   // try again after a delay; counts as an attempt
	JobDead                    // give up: move the job to the dead-letter queue
	JobDefer                   // try again after a delay without counting an attempt (a backend is down)
)
