// Package embedding is the gRPC client for the Rust embedding sidecar.
package embedding

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	pb "github.com/perryprojects/qdrant-prototype/internal/infra/embedding/embedderpb"
)

// ErrInvalidInput marks input the sidecar cannot embed (undecodable image, empty text, ...).
// Retrying will not help.
var ErrInvalidInput = errors.New("embedding: invalid input")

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
}

// Result is a single embedding.
type Result struct {
	Model     string
	Dim       int
	Embedding []float32
}

// Item is one slot of a batch result: either an embedding or the reason this item is invalid.
type Item struct {
	Embedding []float32
	Err       error // wraps ErrInvalidInput
}

// Batch holds the results in request order.
type Batch struct {
	Model string
	Dim   int
	Items []Item
}

type Client struct {
	conn    *grpc.ClientConn
	rpc     pb.EmbedderClient
	timeout time.Duration

	// Limits learned from GetInfo (zero until Info was called successfully).
	maxItems atomic.Int64
	maxBytes atomic.Int64
}

// Option configures New.
type Option func(*Client)

// WithTimeout sets the per-call timeout for embedding requests (default 2 minutes).
func WithTimeout(d time.Duration) Option { return func(c *Client) { c.timeout = d } }

// New creates a client for host:port. The connection is established lazily and re-established
// automatically.
func New(addr string, opts ...Option) (*Client, error) {
	conn, err := grpc.NewClient(addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()), // internal network; put TLS/mesh in front if needed
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxRecvMsgSize)),
		// The default reconnect backoff grows to 2 minutes, which would outlast the worker's retries after
		// a short sidecar restart. Calls still fail fast while the connection is down.
		grpc.WithConnectParams(grpc.ConnectParams{
			Backoff:           backoff.Config{BaseDelay: time.Second, Multiplier: 1.6, Jitter: 0.2, MaxDelay: 5 * time.Second},
			MinConnectTimeout: 5 * time.Second,
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("embedding: %w", err)
	}
	c := &Client{conn: conn, rpc: pb.NewEmbedderClient(conn), timeout: 2 * time.Minute}
	for _, o := range opts {
		o(c)
	}
	return c, nil
}

func (c *Client) Close() error { return c.conn.Close() }

func (c *Client) Info(ctx context.Context) (Info, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	r, err := c.rpc.GetInfo(ctx, &pb.InfoRequest{})
	if err != nil {
		return Info{}, wrap(err)
	}
	if r.Model == "" || r.Dim == 0 {
		return Info{}, fmt.Errorf("embedding: sidecar returned incomplete info %+v", r)
	}
	if r.MaxRequestItems > 0 {
		c.maxItems.Store(int64(r.MaxRequestItems))
	}
	if r.MaxRequestBytes > 0 {
		c.maxBytes.Store(int64(r.MaxRequestBytes) - 1<<20) // leave room for framing
	}
	return Info{
		Model: r.Model, Dim: int(r.Dim), Device: r.Device,
		MaxImageBatch: int(r.MaxImageBatch), MaxTextBatch: int(r.MaxTextBatch),
		MaxRequestItems: int(r.MaxRequestItems), MaxRequestBytes: int64(r.MaxRequestBytes),
	}, nil
}

// EmbedText embeds one text. For many texts use EmbedTexts.
func (c *Client) EmbedText(ctx context.Context, text string) (Result, error) {
	b, err := c.EmbedTexts(ctx, []string{text})
	if err != nil {
		return Result{}, err
	}
	return single(b)
}

// EmbedImage embeds one image. For many images use EmbedImages.
func (c *Client) EmbedImage(ctx context.Context, image []byte) (Result, error) {
	b, err := c.EmbedImages(ctx, [][]byte{image})
	if err != nil {
		return Result{}, err
	}
	return single(b)
}

func single(b Batch) (Result, error) {
	it := b.Items[0]
	if it.Err != nil {
		return Result{}, it.Err
	}
	return Result{Model: b.Model, Dim: b.Dim, Embedding: it.Embedding}, nil
}

// EmbedTexts embeds many texts; invalid ones are reported per item. A returned error means the
// whole call failed (sidecar unreachable/overloaded/internal error) and may be retried as a unit.
func (c *Client) EmbedTexts(ctx context.Context, texts []string) (Batch, error) {
	sizes := make([]int, len(texts))
	for i, t := range texts {
		sizes[i] = len(t)
	}
	return c.chunked(ctx, sizes, func(ctx context.Context, from, to int) (*pb.EmbedResponse, error) {
		return c.rpc.EmbedTexts(ctx, &pb.EmbedTextsRequest{Texts: texts[from:to]})
	})
}

// EmbedImages embeds many images; invalid ones are reported per item. Large batches are split into
// several requests that respect the sidecar's item and byte limits.
func (c *Client) EmbedImages(ctx context.Context, images [][]byte) (Batch, error) {
	sizes := make([]int, len(images))
	for i, im := range images {
		sizes[i] = len(im)
	}
	return c.chunked(ctx, sizes, func(ctx context.Context, from, to int) (*pb.EmbedResponse, error) {
		return c.rpc.EmbedImages(ctx, &pb.EmbedImagesRequest{Images: images[from:to]})
	})
}

func (c *Client) chunked(ctx context.Context, sizes []int, call func(ctx context.Context, from, to int) (*pb.EmbedResponse, error)) (Batch, error) {
	if len(sizes) == 0 {
		return Batch{}, errors.New("embedding: empty batch")
	}
	maxItems, maxBytes := int(c.maxItems.Load()), c.maxBytes.Load()
	if maxItems <= 0 {
		maxItems = defaultMaxItems
	}
	if maxBytes <= 0 {
		maxBytes = defaultMaxBytes
	}
	var out Batch
	for _, r := range splitRanges(sizes, maxItems, maxBytes) {
		cctx, cancel := context.WithTimeout(ctx, c.timeout)
		resp, err := call(cctx, r[0], r[1])
		cancel()
		if err != nil {
			return Batch{}, wrap(err)
		}
		if len(resp.Results) != r[1]-r[0] {
			return Batch{}, fmt.Errorf("embedding: sidecar returned %d results for %d items", len(resp.Results), r[1]-r[0])
		}
		if out.Model == "" {
			out.Model, out.Dim = resp.Model, int(resp.Dim)
		} else if out.Model != resp.Model {
			return Batch{}, fmt.Errorf("embedding: model changed during a batch (%q -> %q)", out.Model, resp.Model)
		}
		for i, res := range resp.Results {
			switch o := res.Outcome.(type) {
			case *pb.ItemResult_Embedding:
				if len(o.Embedding.Values) != int(resp.Dim) || resp.Dim == 0 {
					return Batch{}, fmt.Errorf("embedding: item %d has %d values for dim %d", r[0]+i, len(o.Embedding.Values), resp.Dim)
				}
				out.Items = append(out.Items, Item{Embedding: o.Embedding.Values})
			case *pb.ItemResult_InvalidInput:
				out.Items = append(out.Items, Item{Err: fmt.Errorf("%w: %s", ErrInvalidInput, o.InvalidInput)})
			default:
				return Batch{}, fmt.Errorf("embedding: item %d has no outcome", r[0]+i)
			}
		}
	}
	return out, nil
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
	return fmt.Errorf("embedding: sidecar returned %s: %s", st.Code(), st.Message())
}
