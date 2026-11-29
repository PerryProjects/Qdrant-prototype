// Package qdrant is a minimal client for the Qdrant REST API (query API, Qdrant >= 1.10).
//
// Only what the service needs: ensure collection, batch upsert, nearest-neighbour query.
// A point holds the vector plus a payload of {model}; the point ID is the image UUID,
// which makes upserts idempotent.
package qdrant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/perryprojects/qdrant-prototype/internal/config"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
)

// Payload fields that every search filters on: the embedding model and the owner (a user ID).
const (
	payloadModel = "model"
	payloadOwner = "owner"
)

const (
	requestTimeout   = 30 * time.Second
	maxResponseBytes = 16 << 20
	maxErrorBody     = 300 // longest response body kept in an error message

	dialTimeout     = 5 * time.Second
	keepAlive       = 30 * time.Second
	idleConnTimeout = 90 * time.Second
	maxIdleConns    = 32
)

// Client talks to Qdrant's REST API.
type Client struct {
	base       string
	collection string
	apiKey     string
	http       *http.Client
}

// transport keeps idle connections for concurrent callers. The default transport keeps only two idle
// connections per host, so a burst of searches over HTTP/1.1 (and every TLS handshake to Qdrant Cloud with
// it) would open new connections again and again.
func transport() *http.Transport {
	return &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: dialTimeout, KeepAlive: keepAlive}).DialContext,
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        maxIdleConns,
		MaxIdleConnsPerHost: maxIdleConns,
		IdleConnTimeout:     idleConnTimeout,
		TLSHandshakeTimeout: dialTimeout,
	}
}

// New creates a client for cfg.Collection at cfg.URL (e.g. http://localhost:6333). A non-empty cfg.APIKey is sent
// in the `api-key` header (Qdrant Cloud, secured deployments).
func New(cfg config.Qdrant) *Client {
	return &Client{
		base:       strings.TrimRight(cfg.URL, "/"),
		collection: cfg.Collection,
		apiKey:     cfg.APIKey,
		http:       &http.Client{Timeout: requestTimeout, Transport: transport()},
	}
}

type apiError struct {
	Status int
	Body   string
}

// ErrUnavailable marks a Qdrant that cannot take the request right now (unreachable, overloaded, gateway
// errors). It matches with [errors.Is], also for the HTTP errors below.
var ErrUnavailable = domain.ClassError("qdrant: unavailable", domain.ErrBackendDown)

// Is lets [errors.Is] match ErrUnavailable (and so domain.ErrBackendDown) for HTTP statuses that mean "try again
// later".
func (e *apiError) Is(target error) bool {
	return (target == ErrUnavailable || target == domain.ErrBackendDown) &&
		(e.Status == http.StatusTooManyRequests || e.Status >= http.StatusBadGateway && e.Status <= http.StatusGatewayTimeout)
}

func (e *apiError) Error() string { return fmt.Sprintf("qdrant: HTTP %d: %s", e.Status, e.Body) }

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.apiKey != "" {
		req.Header.Set("Api-Key", c.apiKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("qdrant: %w: %w", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("qdrant: reading response: %w", err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		msg := string(data)
		if len(msg) > maxErrorBody {
			msg = msg[:maxErrorBody]
		}
		return &apiError{Status: resp.StatusCode, Body: msg}
	}
	if out != nil {
		if err = json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("qdrant: decoding response: %w", err)
		}
	}
	return nil
}

func (c *Client) path(suffix string) string {
	return "/collections/" + url.PathEscape(c.collection) + suffix
}

// EnsureCollection creates the collection (cosine distance, given vector size) if missing, and
// verifies size/distance if it exists. It also creates a keyword index on the `model` payload field.
// Several replicas may start at once: a "already exists" answer to the create request is not an error,
// the collection is then verified like any existing one.
func (c *Client) EnsureCollection(ctx context.Context, dim int) error {
	return c.ensureCollection(ctx, dim, false)
}

func (c *Client) ensureCollection(ctx context.Context, dim int, lostRace bool) error {
	var info struct {
		Result struct {
			Config struct {
				Params struct {
					Vectors json.RawMessage `json:"vectors"`
				} `json:"params"`
			} `json:"config"`
		} `json:"result"`
	}
	err := c.do(ctx, http.MethodGet, c.path(""), nil, &info)
	var ae *apiError
	switch {
	case err == nil:
		var v struct {
			Size     int    `json:"size"`
			Distance string `json:"distance"`
		}
		if json.Unmarshal(info.Result.Config.Params.Vectors, &v) != nil || v.Size == 0 {
			return fmt.Errorf(
				"qdrant: collection %q does not use a single unnamed vector; use a fresh collection",
				c.collection,
			)
		}
		if v.Size != dim || !strings.EqualFold(v.Distance, "Cosine") {
			return fmt.Errorf(
				"qdrant: collection %q has size=%d distance=%s, but the embedding model needs size=%d distance=Cosine; "+
					"switching models requires a new collection (change QDRANT_COLLECTION) and a full re-index",
				c.collection,
				v.Size,
				v.Distance,
				dim,
			)
		}
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		// float16 halves the storage and memory of the vectors. On 50k normalised 768-d embeddings it kept the
		// recall of float32 (0.994 vs 0.993 against exact search) and the same latency; int8 and binary
		// quantization lost recall on the same data. Existing collections keep their type.
		req := map[string]any{"vectors": map[string]any{"size": dim, "distance": "Cosine", "datatype": "float16"}}
		err = c.do(ctx, http.MethodPut, c.path(""), req, nil)
		if errors.As(err, &ae) && ae.Status == http.StatusConflict && !lostRace {
			return c.ensureCollection(ctx, dim, true) // another replica created it first
		}
		if err != nil {
			return fmt.Errorf("creating collection: %w", err)
		}
	default:
		return err
	}
	// Creating an index that exists is a no-op, so collections from before the owner field get it too. The owner index
	// is a tenant index: Qdrant keeps each owner's points together, so a filtered search reads only that owner's data.
	for _, idx := range []map[string]any{
		{"field_name": payloadModel, "field_schema": "keyword"},
		{"field_name": payloadOwner, "field_schema": map[string]any{"type": "keyword", "is_tenant": true}},
	} {
		if err = c.do(ctx, http.MethodPut, c.path("/index?wait=true"), idx, nil); err != nil {
			return fmt.Errorf("creating payload index: %w", err)
		}
	}
	return nil
}

// UpsertBatch stores (or overwrites) the vectors in a single request.
func (c *Client) UpsertBatch(ctx context.Context, points []domain.VectorPoint) error {
	if len(points) == 0 {
		return nil
	}
	pts := make([]map[string]any, len(points))
	for i, p := range points {
		pts[i] = map[string]any{
			"id":      p.ID,
			"vector":  p.Vector,
			"payload": map[string]any{payloadModel: p.Model, payloadOwner: p.Owner},
		}
	}
	return c.do(ctx, http.MethodPut, c.path("/points?wait=true"), map[string]any{"points": pts}, nil)
}

// scopeFilter restricts a query to the vectors of the scope's model and owner and leaves out the points `exclude`.
func scopeFilter(scope domain.VectorScope, exclude ...string) map[string]any {
	f := map[string]any{
		"must": []map[string]any{
			{"key": payloadModel, "match": map[string]any{"value": scope.Model}},
			{"key": payloadOwner, "match": map[string]any{"value": scope.Owner}},
		},
	}
	if len(exclude) > 0 {
		f["must_not"] = []map[string]any{{"has_id": exclude}}
	}
	return f
}

// query runs one Query API request and returns the hits (IDs and scores only).
func (c *Client) query(ctx context.Context, query any, limit int, filter map[string]any) ([]domain.VectorHit, error) {
	req := map[string]any{
		"query":        query,
		"limit":        limit,
		"with_payload": false, // the ID is all we need
		"filter":       filter,
	}
	var resp struct {
		Result struct {
			Points []struct {
				ID    string  `json:"id"`
				Score float32 `json:"score"`
			} `json:"points"`
		} `json:"result"`
	}
	if err := c.do(ctx, http.MethodPost, c.path("/points/query"), req, &resp); err != nil {
		return nil, err
	}
	hits := make([]domain.VectorHit, len(resp.Result.Points))
	for i, p := range resp.Result.Points {
		hits[i] = domain.VectorHit{ID: p.ID, Score: p.Score}
	}
	return hits, nil
}

// Search returns the nearest points, restricted to the scope (model and owner).
func (c *Client) Search(
	ctx context.Context,
	vector []float32,
	limit int,
	scope domain.VectorScope,
) ([]domain.VectorHit, error) {
	return c.query(ctx, vector, limit, scopeFilter(scope))
}

// Recommend returns the points nearest to the stored vectors of the `positive` points (Qdrant's recommend query,
// strategy average_vector), restricted to the scope and without the examples themselves.
func (c *Client) Recommend(
	ctx context.Context,
	positive []string,
	limit int,
	scope domain.VectorScope,
) ([]domain.VectorHit, error) {
	q := map[string]any{"recommend": map[string]any{"positive": positive, "strategy": "average_vector"}}
	return c.query(ctx, q, limit, scopeFilter(scope, positive...))
}

// Vectors returns the stored vectors of the given points. Unknown IDs are missing from the result.
func (c *Client) Vectors(ctx context.Context, ids []string) (map[string][]float32, error) {
	req := map[string]any{"ids": ids, "with_vector": true, "with_payload": false}
	var resp struct {
		Result []struct {
			ID     string    `json:"id"`
			Vector []float32 `json:"vector"`
		} `json:"result"`
	}
	if err := c.do(ctx, http.MethodPost, c.path("/points"), req, &resp); err != nil {
		return nil, err
	}
	out := make(map[string][]float32, len(resp.Result))
	for _, p := range resp.Result {
		out[p.ID] = p.Vector
	}
	return out, nil
}
