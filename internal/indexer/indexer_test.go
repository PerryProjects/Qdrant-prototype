package indexer_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/perryprojects/qdrant-prototype/internal/db"
	"github.com/perryprojects/qdrant-prototype/internal/embedding"
	"github.com/perryprojects/qdrant-prototype/internal/indexer"
	"github.com/perryprojects/qdrant-prototype/internal/queue"
	"github.com/perryprojects/qdrant-prototype/internal/storage"
)

type fakes struct {
	img       db.Image
	getErr    error
	blobErr   error
	embedErr  error
	embedRes  embedding.Result
	upsertErr error

	upserts   int
	indexed   string
	failedMsg string
	embeds    int
}

func (f *fakes) Get(context.Context, uuid.UUID) (db.Image, error) { return f.img, f.getErr }
func (f *fakes) MarkIndexed(_ context.Context, _ uuid.UUID, model string) error {
	f.indexed = model
	return nil
}
func (f *fakes) MarkFailed(_ context.Context, _ uuid.UUID, msg string) error {
	f.failedMsg = msg
	return nil
}
func (f *fakes) GetBlob(context.Context, string, int64) ([]byte, error) {
	return []byte("img"), f.blobErr
}
func (f *fakes) EmbedImage(context.Context, []byte) (embedding.Result, error) {
	f.embeds++
	return f.embedRes, f.embedErr
}
func (f *fakes) Upsert(context.Context, string, []float32, string) error {
	f.upserts++
	return f.upsertErr
}

type blobs struct{ f *fakes }

func (b blobs) Get(ctx context.Context, k string, n int64) ([]byte, error) {
	return b.f.GetBlob(ctx, k, n)
}

func setup() (*fakes, *indexer.Indexer, queue.Job) {
	id := uuid.New()
	f := &fakes{
		img:      db.Image{ID: id, S3Key: "images/" + id.String(), Status: db.StatusPending},
		embedRes: embedding.Result{Model: "m1", Dim: 2, Embedding: []float32{1, 0}},
	}
	ix := &indexer.Indexer{Repo: f, Blobs: blobs{f}, Embedder: f, Vectors: f, Model: "m1", MaxAttempts: 3}
	return f, ix, queue.Job{ImageID: id.String()}
}

func TestSuccess(t *testing.T) {
	f, ix, job := setup()
	if out := ix.Handle(context.Background(), job, 1); out != queue.Done {
		t.Fatalf("outcome %v", out)
	}
	if f.upserts != 1 || f.indexed != "m1" || f.failedMsg != "" {
		t.Fatalf("upserts=%d indexed=%q failed=%q", f.upserts, f.indexed, f.failedMsg)
	}
}

func TestSkipsAlreadyIndexedUnlessForced(t *testing.T) {
	f, ix, job := setup()
	f.img.Status, f.img.Model = db.StatusIndexed, "m1"
	if out := ix.Handle(context.Background(), job, 1); out != queue.Done || f.embeds != 0 {
		t.Fatalf("outcome %v embeds=%d; want skipped", out, f.embeds)
	}
	job.Force = true
	if out := ix.Handle(context.Background(), job, 1); out != queue.Done || f.embeds != 1 || f.upserts != 1 {
		t.Fatalf("forced: outcome %v embeds=%d upserts=%d", out, f.embeds, f.upserts)
	}
	// Indexed by a different (older) model => must be re-embedded even without force.
	f.img.Model, job.Force = "old", false
	if ix.Handle(context.Background(), job, 1); f.embeds != 2 {
		t.Fatalf("image of an old model must be re-embedded, embeds=%d", f.embeds)
	}
}

func TestPermanentFailuresGoDeadImmediately(t *testing.T) {
	cases := map[string]func(*fakes){
		"undecodable image": func(f *fakes) { f.embedErr = fmt.Errorf("%w: boom", embedding.ErrInvalidInput) },
		"missing object":    func(f *fakes) { f.blobErr = fmt.Errorf("%w: k", storage.ErrNotFound) },
		"missing row":       func(f *fakes) { f.getErr = db.ErrNotFound },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			f, ix, job := setup()
			mutate(f)
			if out := ix.Handle(context.Background(), job, 1); out != queue.Dead {
				t.Fatalf("outcome %v, want Dead", out)
			}
			if f.upserts != 0 {
				t.Fatal("nothing must be written to Qdrant")
			}
			if name != "missing row" && f.failedMsg == "" {
				t.Fatal("failure must be recorded in the database")
			}
		})
	}
}

func TestTransientFailureRetriesThenGivesUp(t *testing.T) {
	f, ix, job := setup()
	f.upsertErr = errors.New("qdrant down")
	for attempt := 1; attempt < 3; attempt++ {
		if out := ix.Handle(context.Background(), job, attempt); out != queue.Retry {
			t.Fatalf("attempt %d: outcome %v, want Retry", attempt, out)
		}
		if f.failedMsg != "" {
			t.Fatalf("attempt %d: must not mark failed before the last attempt", attempt)
		}
	}
	if out := ix.Handle(context.Background(), job, 3); out != queue.Dead {
		t.Fatalf("last attempt: outcome %v, want Dead", out)
	}
	if f.failedMsg == "" || f.indexed != "" {
		t.Fatalf("failed=%q indexed=%q", f.failedMsg, f.indexed)
	}
}

func TestModelSwapUnderneathIsNotWritten(t *testing.T) {
	f, ix, job := setup()
	f.embedRes.Model = "m2"
	if out := ix.Handle(context.Background(), job, 1); out != queue.Retry {
		t.Fatalf("outcome %v, want Retry", out)
	}
	if f.upserts != 0 {
		t.Fatal("a vector of a different model must never be written")
	}
}

func TestMalformedJobID(t *testing.T) {
	_, ix, _ := setup()
	if out := ix.Handle(context.Background(), queue.Job{ImageID: "not-a-uuid"}, 1); out != queue.Dead {
		t.Fatalf("outcome %v, want Dead", out)
	}
}
