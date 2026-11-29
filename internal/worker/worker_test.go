package worker_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/infra/embedding"
	"github.com/perryprojects/qdrant-prototype/internal/infra/postgres"
	"github.com/perryprojects/qdrant-prototype/internal/infra/qdrant"
	"github.com/perryprojects/qdrant-prototype/internal/infra/s3"
	"github.com/perryprojects/qdrant-prototype/internal/logging"
	"github.com/perryprojects/qdrant-prototype/internal/worker"
)

// env wires fakes for every dependency and records how they were used.
type env struct {
	mu   sync.Mutex
	rows map[uuid.UUID]domain.Image

	blobErr  map[string]error // by s3 key
	blobData map[string]string
	embedErr error
	embedBad map[string]bool // blob content -> invalid_input
	embedMod string
	// embedMaxItems: a call with more images fails as a request-level error (like the sidecar's INVALID_ARGUMENT)
	embedMaxItems int
	upsertErr     error
	getErr        error

	getManyCalls     int
	markIndexedCalls int
	markErr          error
	embedCalls       []int // items per EmbedImages call
	upsertCalls      [][]domain.VectorPoint
	indexed          map[uuid.UUID]string
	failed           map[uuid.UUID]string
	maxFetchActive   int
	fetchActive      int
}

func newEnv() *env {
	return &env{rows: map[uuid.UUID]domain.Image{}, blobErr: map[string]error{}, blobData: map[string]string{},
		embedBad: map[string]bool{}, embedMod: "m1", indexed: map[uuid.UUID]string{}, failed: map[uuid.UUID]string{}}
}

// ownerID owns every image of the tests.
const ownerID = "00000000-0000-0000-0000-0000000000aa"

func (e *env) add(content string) domain.QueuedJob {
	id := uuid.New()
	key := "images/" + id.String()
	owner := uuid.MustParse(ownerID)
	e.rows[id] = domain.Image{ID: id, OwnerID: &owner, S3Key: key, Status: domain.StatusPending}
	e.blobData[key] = content
	return domain.QueuedJob{Job: domain.IndexJob{ImageID: id.String()}, Attempt: 1}
}

func (e *env) GetMany(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]domain.Image, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.getManyCalls++
	if e.getErr != nil {
		return nil, e.getErr
	}
	out := map[uuid.UUID]domain.Image{}
	for _, id := range ids {
		if r, ok := e.rows[id]; ok {
			out[id] = r
		}
	}
	return out, nil
}
func (e *env) MarkIndexed(_ context.Context, ids []uuid.UUID, model string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.markIndexedCalls++
	if e.markErr != nil {
		return e.markErr
	}
	for _, id := range ids {
		e.indexed[id] = model
	}
	return nil
}
func (e *env) MarkFailed(_ context.Context, id uuid.UUID, msg string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.failed[id] = msg
	return nil
}
func (e *env) Get(_ context.Context, key string, _ int64) ([]byte, error) {
	e.mu.Lock()
	e.fetchActive++
	if e.fetchActive > e.maxFetchActive {
		e.maxFetchActive = e.fetchActive
	}
	err, data := e.blobErr[key], e.blobData[key]
	e.mu.Unlock()
	defer func() { e.mu.Lock(); e.fetchActive--; e.mu.Unlock() }()
	if err != nil {
		return nil, err
	}
	return []byte(data), nil
}
func (e *env) EmbedImages(_ context.Context, imgs [][]byte) (domain.EmbeddingBatch, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.embedCalls = append(e.embedCalls, len(imgs))
	if e.embedErr != nil {
		return domain.EmbeddingBatch{}, e.embedErr
	}
	if e.embedMaxItems > 0 && len(imgs) > e.embedMaxItems {
		return domain.EmbeddingBatch{}, fmt.Errorf(
			"%w: too many items: %d > %d",
			embedding.ErrInvalidInput,
			len(imgs),
			e.embedMaxItems,
		)
	}
	b := domain.EmbeddingBatch{Model: e.embedMod}
	for _, im := range imgs {
		if e.embedBad[string(im)] {
			b.Items = append(
				b.Items,
				domain.EmbeddingItem{Err: fmt.Errorf("%w: cannot decode image", embedding.ErrInvalidInput)},
			)
		} else {
			b.Items = append(b.Items, domain.EmbeddingItem{Vector: []float32{float32(len(im)), 1}})
		}
	}
	return b, nil
}
func (e *env) UpsertBatch(_ context.Context, pts []domain.VectorPoint) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.upsertErr != nil {
		return e.upsertErr
	}
	e.upsertCalls = append(e.upsertCalls, pts)
	return nil
}

func (e *env) indexer() *worker.Indexer {
	return worker.New(worker.Deps{Repo: e, Blobs: e, Embedder: e, Vectors: e, Log: logging.Nop()}, "m1", 3)
}

func ids(items ...domain.QueuedJob) []uuid.UUID {
	var out []uuid.UUID
	for _, it := range items {
		out = append(out, uuid.MustParse(it.Job.ImageID))
	}
	return out
}

func TestBatchUsesOneQueryOneRPCAndOneUpsert(t *testing.T) {
	t.Parallel()
	e := newEnv()
	items := []domain.QueuedJob{e.add("a"), e.add("bb"), e.add("ccc"), e.add("dddd")}
	out := e.indexer().HandleBatch(context.Background(), items)
	for i, o := range out {
		if o != domain.JobDone {
			t.Fatalf("item %d: outcome %v", i, o)
		}
	}
	if e.getManyCalls != 1 || len(e.embedCalls) != 1 || e.embedCalls[0] != 4 || len(e.upsertCalls) != 1 ||
		len(e.upsertCalls[0]) != 4 ||
		e.markIndexedCalls != 1 {
		t.Fatalf(
			"db queries=%d, sidecar calls=%v, upserts=%d, status updates=%d: want 1 / [4] / 1 request with 4 points / 1",
			e.getManyCalls,
			e.embedCalls,
			len(e.upsertCalls),
			e.markIndexedCalls,
		)
	}
	// Each point must carry its own image's vector (order mix-ups would silently corrupt the index).
	for i, p := range e.upsertCalls[0] {
		if p.ID != items[i].Job.ImageID || p.Model != "m1" || p.Owner != ownerID || p.Vector[0] != float32(i+1) {
			t.Fatalf("point %d = %+v", i, p)
		}
	}
	for _, id := range ids(items...) {
		if e.indexed[id] != "m1" {
			t.Fatalf("%s not marked indexed", id)
		}
	}
}

func TestOneBadImageDoesNotAffectTheRest(t *testing.T) {
	t.Parallel()
	e := newEnv()
	good1, bad, good2 := e.add("a"), e.add("corrupt"), e.add("ccc")
	e.embedBad["corrupt"] = true
	out := e.indexer().HandleBatch(context.Background(), []domain.QueuedJob{good1, bad, good2})
	if out[0] != domain.JobDone || out[1] != domain.JobDead || out[2] != domain.JobDone {
		t.Fatalf("outcomes = %v", out)
	}
	if len(e.embedCalls) != 1 || e.embedCalls[0] != 3 || len(e.upsertCalls) != 1 || len(e.upsertCalls[0]) != 2 {
		t.Fatalf("embed calls %v, upserts %v", e.embedCalls, e.upsertCalls)
	}
	badID := ids(bad)[0]
	if e.failed[badID] == "" || e.indexed[badID] != "" {
		t.Fatalf("bad image must be recorded as failed only: failed=%q indexed=%q", e.failed[badID], e.indexed[badID])
	}
	if len(e.indexed) != 2 {
		t.Fatalf("indexed %d, want 2", len(e.indexed))
	}
}

func TestSkipsIndexedUnlessForcedOrOtherModel(t *testing.T) {
	t.Parallel()
	e := newEnv()
	it := e.add("a")
	id := ids(it)[0]
	r := e.rows[id]
	r.Status, r.Model = domain.StatusIndexed, "m1"
	e.rows[id] = r

	if out := e.indexer().
		HandleBatch(context.Background(), []domain.QueuedJob{it}); out[0] != domain.JobDone ||
		len(e.embedCalls) != 0 {
		t.Fatalf("outcome %v embed calls %v; want skipped", out, e.embedCalls)
	}
	forced := it
	forced.Job.Force = true
	if out := e.indexer().
		HandleBatch(context.Background(), []domain.QueuedJob{forced}); out[0] != domain.JobDone ||
		len(e.embedCalls) != 1 {
		t.Fatalf("forced: outcome %v embed calls %v", out, e.embedCalls)
	}
	r.Model = "old-model" // indexed by an older model -> must be re-embedded without force
	e.rows[id] = r
	e.indexer().HandleBatch(context.Background(), []domain.QueuedJob{it})
	if len(e.embedCalls) != 2 {
		t.Fatalf("image of another model must be re-embedded, calls %v", e.embedCalls)
	}
}

func TestSkippedItemsAreNotSentToTheSidecar(t *testing.T) {
	t.Parallel()
	e := newEnv()
	fresh, done := e.add("a"), e.add("bb")
	id := ids(done)[0]
	r := e.rows[id]
	r.Status, r.Model = domain.StatusIndexed, "m1"
	e.rows[id] = r
	e.indexer().HandleBatch(context.Background(), []domain.QueuedJob{fresh, done})
	if len(e.embedCalls) != 1 || e.embedCalls[0] != 1 {
		t.Fatalf("embed calls %v, want [1]", e.embedCalls)
	}
}

func TestPermanentFailuresGoDeadImmediately(t *testing.T) {
	t.Parallel()
	e := newEnv()
	missingBlob, missingRow := e.add("a"), domain.QueuedJob{Job: domain.IndexJob{ImageID: uuid.NewString()}, Attempt: 1}
	e.blobErr[e.rows[ids(missingBlob)[0]].S3Key] = fmt.Errorf("%w: k", s3.ErrNotFound)
	malformed := domain.QueuedJob{Job: domain.IndexJob{ImageID: "not-a-uuid"}, Attempt: 1}
	ok := e.add("fine")

	out := e.indexer().HandleBatch(context.Background(), []domain.QueuedJob{missingBlob, missingRow, malformed, ok})
	if out[0] != domain.JobDead || out[1] != domain.JobDead || out[2] != domain.JobDead || out[3] != domain.JobDone {
		t.Fatalf("outcomes = %v", out)
	}
	if e.failed[ids(missingBlob)[0]] == "" {
		t.Fatal("missing object must be recorded as failed")
	}
	if len(e.upsertCalls) != 1 || len(e.upsertCalls[0]) != 1 {
		t.Fatalf("only the healthy image may be written: %v", e.upsertCalls)
	}
}

func TestTransientBatchFailureRetriesEveryoneThenGivesUp(t *testing.T) {
	t.Parallel()
	e := newEnv()
	a, b := e.add("a"), e.add("bb")
	e.upsertErr = errors.New("qdrant down")
	for attempt := 1; attempt < 3; attempt++ {
		a.Attempt, b.Attempt = attempt, attempt
		out := e.indexer().HandleBatch(context.Background(), []domain.QueuedJob{a, b})
		if out[0] != domain.JobRetry || out[1] != domain.JobRetry {
			t.Fatalf("attempt %d: outcomes %v, want Retry", attempt, out)
		}
	}
	if len(e.failed) != 0 || len(e.indexed) != 0 {
		t.Fatalf("nothing may be marked before the last attempt: failed=%v indexed=%v", e.failed, e.indexed)
	}
	a.Attempt, b.Attempt = 3, 3
	out := e.indexer().HandleBatch(context.Background(), []domain.QueuedJob{a, b})
	if out[0] != domain.JobDead || out[1] != domain.JobDead || len(e.failed) != 2 || len(e.indexed) != 0 {
		t.Fatalf("last attempt: outcomes %v failed=%d indexed=%d", out, len(e.failed), len(e.indexed))
	}
}

func TestSidecarOutageDefersWithoutUsingAnAttempt(t *testing.T) {
	t.Parallel()
	e := newEnv()
	e.embedErr = fmt.Errorf("%w: sidecar returned Unavailable", embedding.ErrUnavailable)
	a, b := e.add("a"), e.add("bb")
	a.Attempt, b.Attempt = 3, 3 // the last attempt: an ordinary failure would now end in "failed"
	out := e.indexer().HandleBatch(context.Background(), []domain.QueuedJob{a, b})
	if out[0] != domain.JobDefer || out[1] != domain.JobDefer || len(e.upsertCalls) != 0 || len(e.failed) != 0 {
		t.Fatalf(
			"outcomes %v, upserts %d, failed %d: an outage must not fail jobs",
			out,
			len(e.upsertCalls),
			len(e.failed),
		)
	}
}

func TestQdrantOutageDefersWithoutUsingAnAttempt(t *testing.T) {
	t.Parallel()
	e := newEnv()
	e.upsertErr = fmt.Errorf("%w: connection refused", qdrant.ErrUnavailable)
	it := e.add("a")
	it.Attempt = 3
	out := e.indexer().HandleBatch(context.Background(), []domain.QueuedJob{it})
	if out[0] != domain.JobDefer || len(e.failed) != 0 || len(e.indexed) != 0 {
		t.Fatalf("outcomes %v failed %d indexed %d", out, len(e.failed), len(e.indexed))
	}
}

func TestAnUnclassifiedErrorStillCountsAsAnAttempt(t *testing.T) {
	t.Parallel()
	e := newEnv()
	e.embedErr = errors.New("embedding: sidecar returned Internal: boom")
	out := e.indexer().HandleBatch(context.Background(), []domain.QueuedJob{e.add("a")})
	if out[0] != domain.JobRetry {
		t.Fatalf("outcome %v, want Retry", out[0])
	}
}

func TestDatabaseOutageIsTransient(t *testing.T) {
	t.Parallel()
	e := newEnv()
	e.getErr = errors.New("connection refused")
	out := e.indexer().HandleBatch(context.Background(), []domain.QueuedJob{e.add("a")})
	if out[0] != domain.JobRetry || len(e.embedCalls) != 0 {
		t.Fatalf("outcomes %v embed calls %v", out, e.embedCalls)
	}
}

func TestModelSwapUnderneathIsNotWritten(t *testing.T) {
	t.Parallel()
	e := newEnv()
	e.embedMod = "m2"
	a := e.add("a")
	a.Attempt = 3
	out := e.indexer().HandleBatch(context.Background(), []domain.QueuedJob{a, e.add("bb")})
	if out[0] != domain.JobDefer || out[1] != domain.JobDefer || len(e.upsertCalls) != 0 || len(e.failed) != 0 {
		t.Fatalf("outcomes %v upserts %d failed %d: vectors of another model must never be written, "+
			"and the jobs must not end up failed", out, len(e.upsertCalls), len(e.failed))
	}
}

func TestDuplicateJobsInOneBatchAreProcessedOnce(t *testing.T) {
	t.Parallel()
	e := newEnv()
	it := e.add("a")
	out := e.indexer().HandleBatch(context.Background(), []domain.QueuedJob{it, it})
	if out[0] != domain.JobDone || out[1] != domain.JobDone || e.embedCalls[0] != 1 || len(e.upsertCalls[0]) != 1 {
		t.Fatalf("outcomes %v embed %v upsert %v", out, e.embedCalls, e.upsertCalls)
	}
}

func TestDownloadsAreBoundedAndParallel(t *testing.T) {
	t.Parallel()
	e := newEnv()
	var items []domain.QueuedJob
	for i := range 12 {
		items = append(items, e.add(fmt.Sprintf("img%d", i)))
	}
	e.indexer().HandleBatch(context.Background(), items)
	if e.maxFetchActive > 4 { // fetchParallel
		t.Fatalf("%d concurrent downloads, limit 4", e.maxFetchActive)
	}
	if len(e.upsertCalls) != 1 || len(e.upsertCalls[0]) != 12 {
		t.Fatalf("upserts: %v", e.upsertCalls)
	}
}

func TestStatusUpdateFailureRetriesAfterVectorsWereWritten(t *testing.T) {
	t.Parallel()
	e := newEnv()
	e.markErr = errors.New("db down")
	items := []domain.QueuedJob{e.add("a"), e.add("bb")}
	out := e.indexer().HandleBatch(context.Background(), items)
	if out[0] != domain.JobRetry || out[1] != domain.JobRetry {
		t.Fatalf("outcomes %v, want Retry", out)
	}
	if len(e.upsertCalls) != 1 || len(e.indexed) != 0 {
		t.Fatalf(
			"vectors are written (idempotent upsert) but nothing may be marked indexed: upserts=%d indexed=%d",
			len(e.upsertCalls),
			len(e.indexed),
		)
	}
	// Retry succeeds once the database is back; the upsert simply overwrites the same points.
	e.markErr = nil
	out = e.indexer().HandleBatch(context.Background(), items)
	if out[0] != domain.JobDone || out[1] != domain.JobDone || len(e.indexed) != 2 {
		t.Fatalf("after recovery: %v indexed=%d", out, len(e.indexed))
	}
}

func TestStoredFailureTextDoesNotLeakInternals(t *testing.T) {
	t.Parallel()
	e := newEnv()
	it := e.add("a")
	it.Attempt = 3
	e.upsertErr = errors.New(
		`Put "http://10.0.0.7:6333/collections/x/points": dial tcp 10.0.0.7:6333: connection refused`,
	)
	out := e.indexer().HandleBatch(context.Background(), []domain.QueuedJob{it})
	if out[0] != domain.JobDead {
		t.Fatalf("outcome %v, want Dead on the last attempt", out[0])
	}
	for _, msg := range e.failed {
		if strings.Contains(msg, "10.0.0.7") || strings.Contains(msg, "dial tcp") ||
			!strings.Contains(msg, "3 attempts") {
			t.Fatalf("the stored text is shown to users and must stay generic, got %q", msg)
		}
	}
}

func TestAForcedDuplicateInTheSameBatchIsNotLost(t *testing.T) {
	t.Parallel()
	e := newEnv()
	a := e.add("a")
	id := ids(a)[0]
	row := e.rows[id]
	row.Status, row.Model = domain.StatusIndexed, "m1" // already indexed with the current model
	e.rows[id] = row
	forced := a
	forced.Job.Force = true
	out := e.indexer().HandleBatch(context.Background(), []domain.QueuedJob{a, forced})
	if out[0] != domain.JobDone || out[1] != domain.JobDone {
		t.Fatalf("outcomes %v, want Done for both", out)
	}
	if len(e.upsertCalls) != 1 {
		t.Fatalf("the forced re-index must run once, got %d upserts", len(e.upsertCalls))
	}
}

func TestARequestLevelRejectionDoesNotFailEveryImage(t *testing.T) {
	t.Parallel()
	e := newEnv()
	e.embedMaxItems = 1 // the sidecar now accepts one image per call; the worker still sends batches
	items := []domain.QueuedJob{e.add("a"), e.add("bb"), e.add("ccc")}
	out := e.indexer().HandleBatch(context.Background(), items)
	for i, o := range out {
		if o != domain.JobDone {
			t.Fatalf("image %d: outcome %v, want Done (the images are fine)", i, o)
		}
	}
	if len(e.failed) != 0 || len(e.indexed) != 3 {
		t.Fatalf("failed %d indexed %d, want 0 and 3", len(e.failed), len(e.indexed))
	}
}

func TestStorageAndDatabaseOutagesDeferWithoutUsingAnAttempt(t *testing.T) {
	t.Parallel()
	last := func(e *env) domain.QueuedJob {
		it := e.add("a")
		it.Attempt = 3 // the last attempt: an ordinary failure would now end in "failed"
		return it
	}
	for name, setup := range map[string]func(e *env, it domain.QueuedJob){
		"database down while loading": func(e *env, _ domain.QueuedJob) {
			e.getErr = fmt.Errorf("postgres: get images: %w", postgres.ErrUnavailable)
		},
		"object store down": func(e *env, it domain.QueuedJob) {
			e.blobErr[e.rows[ids(it)[0]].S3Key] = fmt.Errorf("s3: get: %w", s3.ErrUnavailable)
		},
		"database down while marking": func(e *env, _ domain.QueuedJob) {
			e.markErr = fmt.Errorf("postgres: mark indexed: %w", postgres.ErrUnavailable)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv()
			it := last(e)
			setup(e, it)
			out := e.indexer().HandleBatch(context.Background(), []domain.QueuedJob{it})
			if out[0] != domain.JobDefer || len(e.failed) != 0 {
				t.Fatalf("outcome %v, failed %d: an outage must defer the job", out[0], len(e.failed))
			}
		})
	}
}
