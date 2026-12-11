// Package embedding is the gRPC client for the Rust embedding sidecar.
package embedding

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
	pb "github.com/perryprojects/qdrant-prototype/internal/infra/embedding/embedderpb"
)

const (
	// Reconnect backoff. The gRPC default grows to 2 minutes, which would outlast the worker's retries
	// after a short sidecar restart. Calls still fail fast while the connection is down.
	backoffBase       = time.Second
	backoffMultiplier = 1.6
	backoffJitter     = 0.2
	backoffMax        = 5 * time.Second
	minConnectTimeout = 5 * time.Second

	defaultCallTimeout = 2 * time.Minute // per embedding call
	infoTimeout        = 10 * time.Second
	translateTimeout   = 3 * time.Second // a translation takes milliseconds; the search falls back to the query
	framingReserve     = 1 << 20         // room for gRPC framing below the sidecar's request size limit
	halfLimit          = 2               // the reserve never exceeds 1/halfLimit of the sidecar's byte limit
)

// ErrInvalidInput marks input the sidecar cannot embed (undecodable image, empty text, ...).
// Retrying will not help.
var ErrInvalidInput = domain.ClassError("embedding: invalid input", domain.ErrPermanent)

// ErrUnavailable marks a sidecar that cannot take the call right now (down, overloaded, timed out). Callers
// that process queued work should wait and try again without blaming the individual item.
var ErrUnavailable = domain.ClassError("embedding: sidecar unavailable", domain.ErrBackendDown)

const (
	defaultMaxItems = 64
	defaultMaxBytes = 64 << 20 // conservative: the sidecar's default request limit is 128 MiB
	maxRecvMsgSize  = 32 << 20
)

type Info struct {
	Model           string
	Dim             int
	Device          string
	MaxImageBatch   int // items per ONNX call on the sidecar (informational)
	MaxTextBatch    int
	MaxRequestItems int
	MaxRequestBytes int64
	// TranslationModel names the model behind Translate; empty when the sidecar does not translate.
	TranslationModel string
	// DocModel names the multilingual text model behind EmbedDocuments (e-mail templates); empty when there is none.
	DocModel string
	DocDim   int
}

type Client struct {
	conn    *grpc.ClientConn
	rpc     pb.EmbedderClient
	timeout time.Duration

	// Limits learned from GetInfo (zero until Info was called successfully).
	maxItems atomic.Int64
	maxBytes atomic.Int64
}

// New creates a client for host:port. The connection is established lazily and re-established
// automatically.
func New(addr string) (*Client, error) {
	conn, err := grpc.NewClient(addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()), // internal network; put TLS/mesh in front if needed
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxRecvMsgSize)),
		// The default reconnect backoff grows to 2 minutes, which would outlast the worker's retries after
		// a short sidecar restart. Calls still fail fast while the connection is down.
		grpc.WithConnectParams(grpc.ConnectParams{
			Backoff: backoff.Config{
				BaseDelay:  backoffBase,
				Multiplier: backoffMultiplier,
				Jitter:     backoffJitter,
				MaxDelay:   backoffMax,
			},
			MinConnectTimeout: minConnectTimeout,
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("embedding: %w", err)
	}
	return &Client{conn: conn, rpc: pb.NewEmbedderClient(conn), timeout: defaultCallTimeout}, nil
}

func (c *Client) Close() error { return c.conn.Close() }

func (c *Client) Info(ctx context.Context) (Info, error) {
	ctx, cancel := context.WithTimeout(ctx, infoTimeout)
	defer cancel()
	r, err := c.rpc.GetInfo(ctx, &pb.InfoRequest{})
	if err != nil {
		return Info{}, wrap(err)
	}
	if r.GetModel() == "" || r.GetDim() == 0 {
		return Info{}, fmt.Errorf("embedding: sidecar returned incomplete info %+v", r)
	}
	if r.GetMaxRequestItems() > 0 {
		c.maxItems.Store(int64(r.GetMaxRequestItems()))
	}
	if r.GetMaxRequestBytes() > 0 {
		limit := toInt64(r.GetMaxRequestBytes())
		// Keep room for framing, but never more than half the limit: with a small limit the reserve alone
		// would leave nothing (or less), and the client would fall back to its large default.
		c.maxBytes.Store(limit - min(framingReserve, limit/halfLimit))
	}
	return Info{
		Model: r.GetModel(), Dim: int(r.GetDim()), Device: r.GetDevice(),
		MaxImageBatch: int(r.GetMaxImageBatch()), MaxTextBatch: int(r.GetMaxTextBatch()),
		MaxRequestItems: int(r.GetMaxRequestItems()), MaxRequestBytes: toInt64(r.GetMaxRequestBytes()),
		TranslationModel: r.GetTranslationModel(),
		DocModel:         r.GetDocModel(), DocDim: int(r.GetDocDim()),
	}, nil
}

// Translate returns the English version of a search query. Text the sidecar does not take for German comes back
// unchanged. A sidecar without a translation model (Info.TranslationModel is empty) refuses the call.
func (c *Client) Translate(ctx context.Context, text string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, translateTimeout)
	defer cancel()
	r, err := c.rpc.Translate(ctx, &pb.TranslateRequest{Text: text})
	if err != nil {
		return "", wrap(err)
	}
	return r.GetText(), nil
}

// EmbedText embeds one text. For many texts use EmbedTexts.
func (c *Client) EmbedText(ctx context.Context, text string) (domain.Embedding, error) {
	b, err := c.EmbedTexts(ctx, []string{text})
	if err != nil {
		return domain.Embedding{}, err
	}
	return single(b)
}

// EmbedImage embeds one image. For many images use EmbedImages.
func (c *Client) EmbedImage(ctx context.Context, image []byte) (domain.Embedding, error) {
	b, err := c.EmbedImages(ctx, [][]byte{image})
	if err != nil {
		return domain.Embedding{}, err
	}
	return single(b)
}

func single(b domain.EmbeddingBatch) (domain.Embedding, error) {
	it := b.Items[0]
	if it.Err != nil {
		return domain.Embedding{}, it.Err
	}
	return domain.Embedding{Model: b.Model, Vector: it.Vector}, nil
}

// EmbedTexts embeds many texts; invalid ones are reported per item. A returned error means the
// whole call failed (sidecar unreachable/overloaded/internal error) and may be retried as a unit.
func (c *Client) EmbedTexts(ctx context.Context, texts []string) (domain.EmbeddingBatch, error) {
	sizes := make([]int, len(texts))
	for i, t := range texts {
		sizes[i] = len(t)
	}
	return c.chunked(ctx, sizes, func(ctx context.Context, from, to int) (*pb.EmbedResponse, error) {
		return c.rpc.EmbedTexts(ctx, &pb.EmbedTextsRequest{Texts: texts[from:to]})
	})
}

// EmbedDocuments embeds texts with the document model (Info.DocModel), like EmbedTexts.
func (c *Client) EmbedDocuments(ctx context.Context, texts []string) (domain.EmbeddingBatch, error) {
	sizes := make([]int, len(texts))
	for i, t := range texts {
		sizes[i] = len(t)
	}
	return c.chunked(ctx, sizes, func(ctx context.Context, from, to int) (*pb.EmbedResponse, error) {
		return c.rpc.EmbedDocuments(ctx, &pb.EmbedTextsRequest{Texts: texts[from:to]})
	})
}

// EmbedImages embeds many images; invalid ones are reported per item. Large batches are split into
// several requests that respect the sidecar's item and byte limits.
func (c *Client) EmbedImages(ctx context.Context, images [][]byte) (domain.EmbeddingBatch, error) {
	sizes := make([]int, len(images))
	for i, im := range images {
		sizes[i] = len(im)
	}
	return c.chunked(ctx, sizes, func(ctx context.Context, from, to int) (*pb.EmbedResponse, error) {
		return c.rpc.EmbedImages(ctx, &pb.EmbedImagesRequest{Images: images[from:to]})
	})
}

func (c *Client) chunked(
	ctx context.Context,
	sizes []int,
	call func(ctx context.Context, from, to int) (*pb.EmbedResponse, error),
) (domain.EmbeddingBatch, error) {
	if len(sizes) == 0 {
		return domain.EmbeddingBatch{}, errors.New("embedding: empty batch")
	}
	maxItems, maxBytes := int(c.maxItems.Load()), c.maxBytes.Load()
	if maxItems <= 0 {
		maxItems = defaultMaxItems
	}
	if maxBytes <= 0 {
		maxBytes = defaultMaxBytes
	}
	var out batch
	for _, r := range splitRanges(sizes, maxItems, maxBytes) {
		cctx, cancel := context.WithTimeout(ctx, c.timeout)
		resp, err := call(cctx, r[0], r[1])
		cancel()
		if err != nil {
			return domain.EmbeddingBatch{}, wrap(err)
		}
		if err = out.add(resp, r[0], r[1]-r[0]); err != nil {
			return domain.EmbeddingBatch{}, err
		}
	}
	return out.EmbeddingBatch, nil
}

// batch collects the chunks of one call; dim must stay the same across them.
type batch struct {
	domain.EmbeddingBatch

	dim int
}

// add validates one chunk response (count, model, dimension, outcomes) and appends its items.
// first is the index of the chunk's first item in the whole batch, used in error messages.
func (b *batch) add(resp *pb.EmbedResponse, first, count int) error {
	if len(resp.GetResults()) != count {
		return fmt.Errorf("embedding: sidecar returned %d results for %d items", len(resp.GetResults()), count)
	}
	switch {
	case b.Model == "":
		b.Model, b.dim = resp.GetModel(), int(resp.GetDim())
	case b.Model != resp.GetModel():
		return fmt.Errorf("embedding: model changed during a batch (%q -> %q)", b.Model, resp.GetModel())
	case b.dim != int(resp.GetDim()):
		return fmt.Errorf("embedding: vector dimension changed during a batch (%d -> %d)", b.dim, resp.GetDim())
	}
	for i, res := range resp.GetResults() {
		switch o := res.GetOutcome().(type) {
		case *pb.ItemResult_Embedding:
			if len(o.Embedding.GetValues()) != int(resp.GetDim()) || resp.GetDim() == 0 {
				return fmt.Errorf(
					"embedding: item %d has %d values for dim %d", first+i, len(o.Embedding.GetValues()), resp.GetDim(),
				)
			}
			b.Items = append(b.Items, domain.EmbeddingItem{Vector: o.Embedding.GetValues()})
		case *pb.ItemResult_InvalidInput:
			b.Items = append(b.Items, domain.EmbeddingItem{Err: fmt.Errorf("%w: %s", ErrInvalidInput, o.InvalidInput)})
		default:
			return fmt.Errorf("embedding: item %d has no outcome", first+i)
		}
	}
	return nil
}

// splitRanges cuts [0,len(sizes)) into consecutive [from,to) ranges with at most maxItems items and
// at most maxBytes total size each. A single item larger than maxBytes gets a range of its own.
func splitRanges(sizes []int, maxItems int, maxBytes int64) [][2]int {
	var out [][2]int
	from, bytes := 0, int64(0)
	for i, s := range sizes {
		if i > from && (i-from >= maxItems || bytes+int64(s) > maxBytes) {
			out = append(out, [2]int{from, i})
			from, bytes = i, 0
		}
		bytes += int64(s)
	}
	return append(out, [2]int{from, len(sizes)})
}

// wrap turns gRPC errors into plain errors; request-level InvalidArgument is permanent.
func wrap(err error) error {
	st, ok := status.FromError(err)
	if !ok {
		return fmt.Errorf("embedding: %w", err)
	}
	if st.Code() == codes.InvalidArgument {
		return fmt.Errorf("%w: %s", ErrInvalidInput, st.Message())
	}
	switch st.Code() { //nolint:exhaustive // every other code is an ordinary failure of this call
	case codes.Unavailable, codes.ResourceExhausted, codes.DeadlineExceeded, codes.Canceled, codes.Aborted:
		return fmt.Errorf("%w: sidecar returned %s: %s", ErrUnavailable, st.Code(), st.Message())
	}
	return fmt.Errorf("embedding: sidecar returned %s: %s", st.Code(), st.Message())
}

// toInt64 converts a protobuf uint64 without wrapping around.
func toInt64(u uint64) int64 {
	if u > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(u)
}
