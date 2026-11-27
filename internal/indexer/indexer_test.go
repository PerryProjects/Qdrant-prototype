package indexer_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/perryprojects/qdrant-prototype/internal/db"
	"github.com/perryprojects/qdrant-prototype/internal/embedding"
	"github.com/perryprojects/qdrant-prototype/internal/indexer"
	"github.com/perryprojects/qdrant-prototype/internal/qdrant"
	"github.com/perryprojects/qdrant-prototype/internal/queue"
	"github.com/perryprojects/qdrant-prototype/internal/storage"
)

// env wires fakes for every dependency and records how they were used.
type env struct {
	mu   sync.Mutex
	rows map[uuid.UUID]db.Image

	blobErr   map[string]error // by s3 key
	blobData  map[string]string
	embedErr  error
	embedBad  map[string]bool // blob content -> invalid_input
	embedMod  string
	upsertErr error
	getErr    error

	getManyCalls   int
	embedCalls     []int // items per EmbedImages call
	upsertCalls    [][]qdrant.Point
	indexed        map[uuid.UUID]string
	failed         map[uuid.UUID]string
	maxFetchActive int
	fetchActive    int
}

func newEnv() *env {
	return &env{rows: map[uuid.UUID]db.Image{}, blobErr: map[string]error{}, blobData: map[string]string{},
		embedBad: map[string]bool{}, embedMod: "m1", indexed: map[uuid.UUID]string{}, failed: map[uuid.UUID]string{}}
}

func (e *env) add(content string) queue.Item {
	id := uuid.New()
	key := "images/" + id.String()
	e.rows[id] = db.Image{ID: id, S3Key: key, Status: db.StatusPending}
	e.blobData[key] = content
	return queue.Item{Job: queue.Job{ImageID: id.String()}, Attempt: 1}
}

func (e *env) GetMany(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]db.Image, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.getManyCalls++
	if e.getErr != nil {
		return nil, e.getErr
	}
	out := map[uuid.UUID]db.Image{}
	for _, id := range ids {
		if r, ok := e.rows[id]; ok {
			out[id] = r
		}
	}
	return out, nil
}
func (e *env) MarkIndexed(_ context.Context, id uuid.UUID, model string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.indexed[id] = model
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
func (e *env) EmbedImages(_ context.Context, imgs [][]byte) (embedding.Batch, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.embedCalls = append(e.embedCalls, len(imgs))
	if e.embedErr != nil {
		return embedding.Batch{}, e.embedErr
	}
	b := embedding.Batch{Model: e.embedMod, Dim: 2}
	for _, im := range imgs {
		if e.embedBad[string(im)] {
			b.Items = append(b.Items, embedding.Item{Err: fmt.Errorf("%w: cannot decode image", embedding.ErrInvalidInput)})
		} else {
			b.Items = append(b.Items, embedding.Item{Embedding: []float32{float32(len(im)), 1}})
		}
	}
	return b, nil
}
func (e *env) UpsertBatch(_ context.Context, pts []qdrant.Point) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.upsertErr != nil {
		return e.upsertErr
	}
	e.upsertCalls = append(e.upsertCalls, pts)
	return nil
}

func (e *env) indexer() *indexer.Indexer {
	return &indexer.Indexer{Repo: e, Blobs: e, Embedder: e, Vectors: e, Model: "m1", MaxAttempts: 3}
}

func ids(items ...queue.Item) []uuid.UUID {
	var out []uuid.UUID
	for _, it := range items {
		out = append(out, uuid.MustParse(it.Job.ImageID))
	}
	return out
}

func TestBatchUsesOneQueryOneRPCAndOneUpsert(t *testing.T) {
	e := newEnv()
	items := []queue.Item{e.add("a"), e.add("bb"), e.add("ccc"), e.add("dddd")}
	out := e.indexer().HandleBatch(context.Background(), items)
	for i, o := range out {
		if o != queue.Done {
			t.Fatalf("item %d: outcome %v", i, o)
		}
	}
	if e.getManyCalls != 1 || len(e.embedCalls) != 1 || e.embedCalls[0] != 4 || len(e.upsertCalls) != 1 || len(e.upsertCalls[0]) != 4 {
		t.Fatalf("db queries=%d, sidecar calls=%v, upserts=%d: want 1 / [4] / 1 request with 4 points", e.getManyCalls, e.embedCalls, len(e.upsertCalls))
	}
	// Each point must carry its own image's vector (order mix-ups would silently corrupt the index).
	for i, p := range e.upsertCalls[0] {
		if p.ID != items[i].Job.ImageID || p.Model != "m1" || p.Vector[0] != float32(i+1) {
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
	e := newEnv()
	good1, bad, good2 := e.add("a"), e.add("corrupt"), e.add("ccc")
	e.embedBad["corrupt"] = true
	out := e.indexer().HandleBatch(context.Background(), []queue.Item{good1, bad, good2})
	if out[0] != queue.Done || out[1] != queue.Dead || out[2] != queue.Done {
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
	e := newEnv()
	it := e.add("a")
	id := ids(it)[0]
	r := e.rows[id]
	r.Status, r.Model = db.StatusIndexed, "m1"
	e.rows[id] = r

	if out := e.indexer().HandleBatch(context.Background(), []queue.Item{it}); out[0] != queue.Done || len(e.embedCalls) != 0 {
		t.Fatalf("outcome %v embed calls %v; want skipped", out, e.embedCalls)
	}
	forced := it
	forced.Job.Force = true
	if out := e.indexer().HandleBatch(context.Background(), []queue.Item{forced}); out[0] != queue.Done || len(e.embedCalls) != 1 {
		t.Fatalf("forced: outcome %v embed calls %v", out, e.embedCalls)
	}
	r.Model = "old-model" // indexed by an older model -> must be re-embedded without force
	e.rows[id] = r
	e.indexer().HandleBatch(context.Background(), []queue.Item{it})
	if len(e.embedCalls) != 2 {
		t.Fatalf("image of another model must be re-embedded, calls %v", e.embedCalls)
	}
}

func TestSkippedItemsAreNotSentToTheSidecar(t *testing.T) {
	e := newEnv()
	fresh, done := e.add("a"), e.add("bb")
	id := ids(done)[0]
	r := e.rows[id]
	r.Status, r.Model = db.StatusIndexed, "m1"
	e.rows[id] = r
	e.indexer().HandleBatch(context.Background(), []queue.Item{fresh, done})
	if len(e.embedCalls) != 1 || e.embedCalls[0] != 1 {
		t.Fatalf("embed calls %v, want [1]", e.embedCalls)
	}
}

func TestPermanentFailuresGoDeadImmediately(t *testing.T) {
	e := newEnv()
	missingBlob, missingRow := e.add("a"), queue.Item{Job: queue.Job{ImageID: uuid.NewString()}, Attempt: 1}
	e.blobErr[e.rows[ids(missingBlob)[0]].S3Key] = fmt.Errorf("%w: k", storage.ErrNotFound)
	malformed := queue.Item{Job: queue.Job{ImageID: "not-a-uuid"}, Attempt: 1}
	ok := e.add("fine")

	out := e.indexer().HandleBatch(context.Background(), []queue.Item{missingBlob, missingRow, malformed, ok})
	if out[0] != queue.Dead || out[1] != queue.Dead || out[2] != queue.Dead || out[3] != queue.Done {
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
	e := newEnv()
	a, b := e.add("a"), e.add("bb")
	e.upsertErr = errors.New("qdrant down")
	for attempt := 1; attempt < 3; attempt++ {
		a.Attempt, b.Attempt = attempt, attempt
		out := e.indexer().HandleBatch(context.Background(), []queue.Item{a, b})
		if out[0] != queue.Retry || out[1] != queue.Retry {
			t.Fatalf("attempt %d: outcomes %v, want Retry", attempt, out)
		}
	}
	if len(e.failed) != 0 || len(e.indexed) != 0 {
		t.Fatalf("nothing may be marked before the last attempt: failed=%v indexed=%v", e.failed, e.indexed)
	}
	a.Attempt, b.Attempt = 3, 3
	out := e.indexer().HandleBatch(context.Background(), []queue.Item{a, b})
	if out[0] != queue.Dead || out[1] != queue.Dead || len(e.failed) != 2 || len(e.indexed) != 0 {
		t.Fatalf("last attempt: outcomes %v failed=%d indexed=%d", out, len(e.failed), len(e.indexed))
	}
}

func TestSidecarOutageIsTransient(t *testing.T) {
	e := newEnv()
	e.embedErr = errors.New("embedding: sidecar returned Unavailable")
	out := e.indexer().HandleBatch(context.Background(), []queue.Item{e.add("a"), e.add("bb")})
	if out[0] != queue.Retry || out[1] != queue.Retry || len(e.upsertCalls) != 0 {
		t.Fatalf("outcomes %v, upserts %d", out, len(e.upsertCalls))
	}
}

func TestDatabaseOutageIsTransient(t *testing.T) {
	e := newEnv()
	e.getErr = errors.New("connection refused")
	out := e.indexer().HandleBatch(context.Background(), []queue.Item{e.add("a")})
	if out[0] != queue.Retry || len(e.embedCalls) != 0 {
		t.Fatalf("outcomes %v embed calls %v", out, e.embedCalls)
	}
}

func TestModelSwapUnderneathIsNotWritten(t *testing.T) {
	e := newEnv()
	e.embedMod = "m2"
	out := e.indexer().HandleBatch(context.Background(), []queue.Item{e.add("a"), e.add("bb")})
	if out[0] != queue.Retry || out[1] != queue.Retry || len(e.upsertCalls) != 0 {
		t.Fatalf("outcomes %v upserts %d: vectors of another model must never be written", out, len(e.upsertCalls))
	}
}

func TestDuplicateJobsInOneBatchAreProcessedOnce(t *testing.T) {
	e := newEnv()
	it := e.add("a")
	out := e.indexer().HandleBatch(context.Background(), []queue.Item{it, it})
	if out[0] != queue.Done || out[1] != queue.Done || e.embedCalls[0] != 1 || len(e.upsertCalls[0]) != 1 {
		t.Fatalf("outcomes %v embed %v upsert %v", out, e.embedCalls, e.upsertCalls)
	}
}

func TestDownloadsAreBoundedAndParallel(t *testing.T) {
	e := newEnv()
	var items []queue.Item
	for i := 0; i < 12; i++ {
		items = append(items, e.add(fmt.Sprintf("img%d", i)))
	}
	ix := e.indexer()
	ix.FetchParallel = 3
	ix.HandleBatch(context.Background(), items)
	if e.maxFetchActive > 3 {
		t.Fatalf("%d concurrent downloads, limit 3", e.maxFetchActive)
	}
	if len(e.upsertCalls) != 1 || len(e.upsertCalls[0]) != 12 {
		t.Fatalf("upserts: %v", e.upsertCalls)
	}
}
