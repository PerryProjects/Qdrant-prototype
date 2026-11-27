package service

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/infra/embedding"
	"github.com/perryprojects/qdrant-prototype/internal/infra/qdrant"
)

type (
	// TextEmbedder turns a query into a vector.
	TextEmbedder interface {
		EmbedText(ctx context.Context, text string) (embedding.Result, error)
	}
	// VectorSearcher finds the nearest image vectors.
	VectorSearcher interface {
		Search(ctx context.Context, vector []float32, limit int, model string) ([]qdrant.Hit, error)
	}
	// ImageLookup loads image metadata for search hits.
	ImageLookup interface {
		GetMany(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]domain.Image, error)
	}
	// Presigner creates time-limited download URLs.
	Presigner interface {
		PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error)
	}
)

// SearchDeps are the dependencies of Search.
type SearchDeps struct {
	Embedder TextEmbedder
	Vectors  VectorSearcher
	Images   ImageLookup
	Blobs    Presigner
	Log      *zap.SugaredLogger
	// Model is the embedding model the indexed vectors come from; results of any other model are
	// never shown and a sidecar that serves another model is refused.
	Model string
}

// Search implements text-to-image search.
type Search struct {
	SearchDeps

	presignTTL time.Duration
}

// SearchOption configures NewSearch.
type SearchOption func(*Search)

// WithSearchPresignTTL sets how long result URLs stay valid (default 15 minutes).
func WithSearchPresignTTL(d time.Duration) SearchOption { return func(s *Search) { s.presignTTL = d } }

// NewSearch creates the service.
func NewSearch(deps SearchDeps, opts ...SearchOption) *Search {
	s := &Search{SearchDeps: deps, presignTTL: defaultPresignTTL}
	for _, o := range opts {
		o(s)
	}
	return s
}

const (
	MaxQueryRunes = 500
	MaxHits       = 50
)

// Hit is one search result.
type Hit struct {
	ImageView

	Score float32
}

// SearchResult is the answer to a query.
type SearchResult struct {
	Query string
	Model string
	Hits  []Hit
}

// Search finds the images that best match the text.
func (s *Search) Search(ctx context.Context, query string, limit int) (SearchResult, error) {
	query = strings.TrimSpace(query)
	switch {
	case query == "":
		return SearchResult{}, domain.NewError(domain.KindInvalid, "invalid_input", "the query must not be empty")
	case utf8.RuneCountInString(query) > MaxQueryRunes:
		return SearchResult{}, domain.NewError(domain.KindInvalid, "invalid_input", "the query is too long")
	case limit < 1 || limit > MaxHits:
		return SearchResult{}, domain.NewError(domain.KindInvalid, "invalid_input", "limit must be between 1 and 50")
	}

	emb, err := s.Embedder.EmbedText(ctx, query)
	if errors.Is(err, embedding.ErrInvalidInput) {
		return SearchResult{}, domain.NewError(domain.KindInvalid, "invalid_input", "the query could not be processed")
	}
	if err != nil {
		s.Log.Errorw("query embedding failed", "err", err)
		return SearchResult{}, domain.NewError(domain.KindUnavailable, "embedding_unavailable", "the embedding service is unavailable").
			Wrap(err)
	}
	if emb.Model != s.Model {
		s.Log.Errorw("sidecar model differs from the indexed model", "sidecar", emb.Model, "expected", s.Model)
		return SearchResult{}, domain.NewError(
			domain.KindUnavailable,
			"model_changed",
			"the embedding model changed; restart the service and re-index",
		)
	}

	hits, err := s.Vectors.Search(ctx, emb.Embedding, limit, s.Model)
	if err != nil {
		s.Log.Errorw("vector search failed", "err", err)
		return SearchResult{}, domain.NewError(domain.KindUnavailable, "search_unavailable", "the vector search is unavailable").
			Wrap(err)
	}

	ids := make([]uuid.UUID, 0, len(hits))
	for _, h := range hits {
		if id, perr := uuid.Parse(h.ID); perr == nil {
			ids = append(ids, id)
		}
	}
	rows, err := s.Images.GetMany(ctx, ids)
	if err != nil {
		return SearchResult{}, err
	}
	out := SearchResult{Query: query, Model: s.Model, Hits: make([]Hit, 0, len(hits))}
	for _, h := range hits { // keep the vector store's ranking
		id, perr := uuid.Parse(h.ID)
		if perr != nil {
			continue
		}
		img, ok := rows[id]
		if !ok {
			continue // vector without a database row (deleted/orphaned): not shown
		}
		var url string
		if url, err = s.Blobs.PresignGet(ctx, img.S3Key, s.presignTTL); err != nil {
			return SearchResult{}, domain.NewError(domain.KindUnavailable, "storage_unavailable", "could not create a download URL").
				Wrap(err)
		}
		out.Hits = append(out.Hits, Hit{Image: img, URL: url, Score: h.Score})
	}
	return out, nil
}
