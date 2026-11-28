package embedding_test

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/perryprojects/qdrant-prototype/internal/infra/embedding"
	pb "github.com/perryprojects/qdrant-prototype/internal/infra/embedding/embedderpb"
)

// fakeSidecar implements the Embedder service. Behaviour is driven by the input content:
//
//	"bad"      -> invalid_input for that item
//	"boom"     -> whole call fails with INTERNAL
//	"busy"     -> whole call fails with RESOURCE_EXHAUSTED
//	"swap"     -> response carries another model name
//	"short"    -> returns a vector with the wrong length
type fakeSidecar struct {
	pb.UnimplementedEmbedderServer

	mu       sync.Mutex
	requests []int // number of items per request
	maxItems uint32
	maxBytes uint64
	// dims, if set, is the vector size announced in the response to the n-th request
	dims []uint32
	// bytesSeen is the size of the largest request payload
	bytesSeen int
}

func (f *fakeSidecar) GetInfo(context.Context, *pb.InfoRequest) (*pb.InfoResponse, error) {
	return &pb.InfoResponse{Model: "m", Dim: 2, Device: "cpu", MaxImageBatch: 16, MaxTextBatch: 16,
		MaxRequestItems: f.maxItems, MaxRequestBytes: f.maxBytes, TranslationModel: "opus-mt-de-en"}, nil
}

// Translate knows one German word; anything else comes back unchanged, as from the real sidecar.
func (f *fakeSidecar) Translate(_ context.Context, r *pb.TranslateRequest) (*pb.TranslateResponse, error) {
	if r.GetText() == "Hund" {
		return &pb.TranslateResponse{Text: "dog", Translated: true}, nil
	}
	return &pb.TranslateResponse{Text: r.GetText()}, nil
}

func (f *fakeSidecar) answer(inputs []string) (*pb.EmbedResponse, error) {
	f.mu.Lock()
	f.requests = append(f.requests, len(inputs))
	n, size := len(f.requests), 0
	for _, in := range inputs {
		size += len(in)
	}
	f.bytesSeen = max(f.bytesSeen, size)
	f.mu.Unlock()
	resp := &pb.EmbedResponse{Model: "m", Dim: 2}
	if n-1 < len(f.dims) {
		resp.Dim = f.dims[n-1]
	}
	for _, in := range inputs {
		switch in {
		case "boom":
			return nil, status.Error(codes.Internal, "embedding failed")
		case "busy":
			return nil, status.Error(codes.ResourceExhausted, "queue full")
		case "swap":
			resp.Model = "other"
		}
		var r pb.ItemResult
		switch in {
		case "bad":
			r.Outcome = &pb.ItemResult_InvalidInput{InvalidInput: "cannot decode image"}
		case "short":
			r.Outcome = &pb.ItemResult_Embedding{Embedding: &pb.Embedding{Values: []float32{1}}}
		default:
			r.Outcome = &pb.ItemResult_Embedding{Embedding: &pb.Embedding{Values: []float32{float32(len(in)), 1}}}
		}
		resp.Results = append(resp.Results, &r)
	}
	return resp, nil
}

func (f *fakeSidecar) EmbedTexts(_ context.Context, r *pb.EmbedTextsRequest) (*pb.EmbedResponse, error) {
	if len(r.GetTexts()) == 0 {
		return nil, status.Error(codes.InvalidArgument, "empty batch")
	}
	return f.answer(r.GetTexts())
}

func (f *fakeSidecar) EmbedImages(_ context.Context, r *pb.EmbedImagesRequest) (*pb.EmbedResponse, error) {
	in := make([]string, len(r.GetImages()))
	for i, b := range r.GetImages() {
		in[i] = string(b)
	}
	return f.answer(in)
}

func start(t *testing.T, f *fakeSidecar) *embedding.Client {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	pb.RegisterEmbedderServer(srv, f)
	go srv.Serve(lis)
	t.Cleanup(srv.Stop)
	c, err := embedding.New(lis.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func TestInfoAndSingles(t *testing.T) {
	t.Parallel()
	c := start(t, &fakeSidecar{maxItems: 64, maxBytes: 128 << 20})
	ctx := context.Background()
	info, err := c.Info(ctx)
	if err != nil || info.Model != "m" || info.Dim != 2 || info.MaxImageBatch != 16 || info.MaxRequestItems != 64 {
		t.Fatalf("info = %+v, %v", info, err)
	}
	r, err := c.EmbedText(ctx, "hallo")
	if err != nil || r.Model != "m" || len(r.Vector) != 2 || r.Vector[0] != 5 {
		t.Fatalf("text = %+v, %v", r, err)
	}
	r, err = c.EmbedImage(ctx, []byte("abc"))
	if err != nil || r.Vector[0] != 3 {
		t.Fatalf("image = %+v, %v", r, err)
	}
}

func TestBatchKeepsOrderAndReportsItemErrors(t *testing.T) {
	t.Parallel()
	f := &fakeSidecar{}
	c := start(t, f)
	b, err := c.EmbedImages(context.Background(), [][]byte{[]byte("a"), []byte("bad"), []byte("ccc")})
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Items) != 3 || b.Model != "m" || len(b.Items[0].Vector) != 2 {
		t.Fatalf("batch = %+v", b)
	}
	if b.Items[0].Vector[0] != 1 || b.Items[2].Vector[0] != 3 {
		t.Fatalf("order not kept: %+v", b.Items)
	}
	if !errors.Is(b.Items[1].Err, embedding.ErrInvalidInput) ||
		!strings.Contains(b.Items[1].Err.Error(), "cannot decode image") {
		t.Fatalf("item 1 error = %v", b.Items[1].Err)
	}
	if len(f.requests) != 1 || f.requests[0] != 3 {
		t.Fatalf("expected ONE request with 3 items, got %v", f.requests)
	}
	// The single-item helper turns an invalid item into an error.
	if _, err = c.EmbedImage(context.Background(), []byte("bad")); !errors.Is(err, embedding.ErrInvalidInput) {
		t.Fatalf("want ErrInvalidInput, got %v", err)
	}
}

func TestErrorClassification(t *testing.T) {
	t.Parallel()
	c := start(t, &fakeSidecar{})
	ctx := context.Background()
	for _, in := range []string{"boom", "busy"} {
		_, err := c.EmbedImage(ctx, []byte(in))
		if err == nil || errors.Is(err, embedding.ErrInvalidInput) {
			t.Errorf("%s must be a transient error, got %v", in, err)
		}
	}
	// A full queue means "try later" for the queued work; an internal error is just a failed call.
	if _, err := c.EmbedImage(ctx, []byte("busy")); !errors.Is(err, embedding.ErrUnavailable) {
		t.Errorf("a full queue must read as unavailable, got %v", err)
	}
	if _, err := c.EmbedImage(ctx, []byte("boom")); errors.Is(err, embedding.ErrUnavailable) {
		t.Errorf("an internal error is not an outage, got %v", err)
	}
	if _, err := c.EmbedImage(ctx, []byte("short")); err == nil || errors.Is(err, embedding.ErrInvalidInput) {
		t.Errorf("wrong-length vector must be rejected as a (transient) protocol error, got %v", err)
	}
	// Request-level INVALID_ARGUMENT is permanent.
	if _, err := c.EmbedTexts(ctx, []string{}); err == nil {
		t.Error("empty batch must be rejected client-side")
	}
}

func TestUnreachableSidecar(t *testing.T) {
	t.Parallel()
	c, err := embedding.New("127.0.0.1:1") // nothing listens here
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err = c.EmbedText(context.Background(), "x"); err == nil || errors.Is(err, embedding.ErrInvalidInput) {
		t.Fatalf("connection failure must be transient, got %v", err)
	} else if !errors.Is(err, embedding.ErrUnavailable) {
		t.Fatalf("an unreachable sidecar is an outage, got %v", err)
	}
}

func TestLargeBatchIsSplitByItemLimit(t *testing.T) {
	t.Parallel()
	f := &fakeSidecar{maxItems: 4, maxBytes: 128 << 20}
	c := start(t, f)
	ctx := context.Background()
	if _, err := c.Info(ctx); err != nil { // learn the limits
		t.Fatal(err)
	}
	texts := make([]string, 10)
	for i := range texts {
		texts[i] = strings.Repeat("x", i+1)
	}
	b, err := c.EmbedTexts(ctx, texts)
	if err != nil || len(b.Items) != 10 {
		t.Fatalf("%v, %d items", err, len(b.Items))
	}
	for i, it := range b.Items {
		if it.Vector[0] != float32(i+1) {
			t.Fatalf("item %d out of order: %v", i, it.Vector)
		}
	}
	if got := f.requests; len(got) != 3 || got[0] != 4 || got[1] != 4 || got[2] != 2 {
		t.Fatalf("requests = %v, want [4 4 2]", got)
	}
}

func TestModelChangeInsideSplitBatchIsDetected(t *testing.T) {
	t.Parallel()
	f := &fakeSidecar{maxItems: 2, maxBytes: 128 << 20}
	c := start(t, f)
	if _, err := c.Info(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The second chunk carries another model name: mixing them would corrupt the index.
	if _, err := c.EmbedTexts(
		context.Background(),
		[]string{"a", "b", "swap", "d"},
	); err == nil ||
		!strings.Contains(err.Error(), "model changed") {
		t.Fatalf("want model-changed error, got %v", err)
	}
}

func TestASmallRequestLimitStillSplitsByBytes(t *testing.T) {
	t.Parallel()
	// the sidecar accepts 600 kB per request, less than the client's reserve for framing
	f := &fakeSidecar{maxItems: 64, maxBytes: 600_000}
	c := start(t, f)
	ctx := context.Background()
	if _, err := c.Info(ctx); err != nil {
		t.Fatal(err)
	}
	images := make([][]byte, 6)
	for i := range images {
		images[i] = []byte(strings.Repeat("x", 200_000))
	}
	if _, err := c.EmbedImages(ctx, images); err != nil {
		t.Fatal(err)
	}
	if f.bytesSeen > 600_000 {
		t.Fatalf(
			"a request carried %d bytes, over the sidecar's limit of 600000 (requests: %v)",
			f.bytesSeen,
			f.requests,
		)
	}
}

func TestVectorSizeMustBeTheSameInEveryChunk(t *testing.T) {
	t.Parallel()
	f := &fakeSidecar{maxItems: 2, maxBytes: 128 << 20, dims: []uint32{2, 3}}
	c := start(t, f)
	ctx := context.Background()
	if _, err := c.Info(ctx); err != nil {
		t.Fatal(err)
	}
	_, err := c.EmbedTexts(ctx, []string{"a", "b", "c", "d"})
	if err == nil || !strings.Contains(err.Error(), "dimension") {
		t.Fatalf("chunks with different vector sizes must be an error, got %v", err)
	}
}

func TestTranslate(t *testing.T) {
	t.Parallel()
	c := start(t, &fakeSidecar{})
	ctx := context.Background()
	if info, err := c.Info(ctx); err != nil || info.TranslationModel != "opus-mt-de-en" {
		t.Fatalf("info = %+v, %v", info, err)
	}
	for in, want := range map[string]string{"Hund": "dog", "red car": "red car"} {
		if got, err := c.Translate(ctx, in); err != nil || got != want {
			t.Fatalf("Translate(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}
