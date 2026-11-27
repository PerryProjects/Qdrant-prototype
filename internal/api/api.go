// Package api implements the HTTP API: upload, search, image details and admin endpoints.
package api

import (
	"bytes"
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/perryprojects/qdrant-prototype/internal/db"
	"github.com/perryprojects/qdrant-prototype/internal/embedding"
	"github.com/perryprojects/qdrant-prototype/internal/qdrant"
	"github.com/perryprojects/qdrant-prototype/internal/queue"
)

//go:embed web/index.html
var webFS embed.FS

// Dependencies as interfaces for testability.
type (
	Repo interface {
		Insert(ctx context.Context, im db.Image) error
		Get(ctx context.Context, id uuid.UUID) (db.Image, error)
		GetMany(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]db.Image, error)
		ListIDs(ctx context.Context, onlyUnindexed bool, after uuid.UUID, limit int) ([]uuid.UUID, error)
		Stats(ctx context.Context) (map[string]int, error)
		Ping(ctx context.Context) error
	}
	Blobs interface {
		Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) error
		PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error)
	}
	TextEmbedder interface {
		EmbedText(ctx context.Context, text string) (embedding.Result, error)
	}
	Vectors interface {
		Search(ctx context.Context, vector []float32, limit int, model string) ([]qdrant.Hit, error)
	}
	Enqueuer interface {
		Enqueue(ctx context.Context, job queue.Job) error
	}
)

type Server struct {
	Repo       Repo
	Blobs      Blobs
	Embedder   TextEmbedder
	Vectors    Vectors
	Queue      Enqueuer
	Model      string // model the vectors in the collection must come from
	PresignTTL time.Duration
	MaxUpload  int64
	AdminToken string
}

var allowedTypes = map[string]bool{"image/jpeg": true, "image/png": true, "image/webp": true, "image/gif": true}

const (
	maxQueryRunes = 500
	maxLimit      = 50
	defaultLimit  = 10
)

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.index)
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("POST /images", s.upload)
	mux.HandleFunc("GET /images/{id}", s.getImage)
	mux.HandleFunc("GET /search", s.search)
	mux.HandleFunc("POST /admin/reindex", s.admin(s.reindex))
	mux.HandleFunc("GET /admin/stats", s.admin(s.stats))
	return logRequests(mux)
}

// ---- helpers ----

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(c int) { r.status = c; r.ResponseWriter.WriteHeader(c) }

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: 200}
		next.ServeHTTP(rec, r)
		slog.Info("request", "method", r.Method, "path", r.URL.Path, "status", rec.status, "ms", time.Since(start).Milliseconds())
	})
}

func (s *Server) admin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.AdminToken == "" {
			writeErr(w, http.StatusNotFound, "admin endpoints are disabled (ADMIN_TOKEN not set)")
			return
		}
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.AdminToken)) != 1 {
			writeErr(w, http.StatusUnauthorized, "invalid or missing bearer token")
			return
		}
		next(w, r)
	}
}

type imageJSON struct {
	ID          string  `json:"id"`
	Filename    string  `json:"filename,omitempty"`
	ContentType string  `json:"content_type,omitempty"`
	Status      string  `json:"status,omitempty"`
	Error       string  `json:"error,omitempty"`
	URL         string  `json:"url,omitempty"`
	Score       float32 `json:"score,omitempty"`
}

// ---- handlers ----

func (s *Server) index(w http.ResponseWriter, _ *http.Request) {
	b, _ := webFS.ReadFile("web/index.html")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(b)
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.Repo.Ping(ctx); err != nil {
		writeErr(w, http.StatusServiceUnavailable, "database unreachable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "model": s.Model})
}

// upload accepts multipart/form-data with a "file" field.
func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, s.MaxUpload+1<<20) // + multipart overhead
	file, hdr, err := r.FormFile("file")
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("upload exceeds %d bytes", s.MaxUpload))
			return
		}
		writeErr(w, http.StatusBadRequest, `expected multipart/form-data with a "file" field`)
		return
	}
	defer file.Close()
	if hdr.Size > s.MaxUpload {
		writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("upload exceeds %d bytes", s.MaxUpload))
		return
	}
	data, err := readAll(file, s.MaxUpload)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctype := http.DetectContentType(data) // sniffed, the client-provided type is not trusted
	if !allowedTypes[ctype] {
		writeErr(w, http.StatusUnsupportedMediaType, "only JPEG, PNG, WebP and GIF images are supported")
		return
	}

	id := uuid.New()
	key := "images/" + id.String()
	if err := s.Blobs.Put(r.Context(), key, bytes.NewReader(data), int64(len(data)), ctype); err != nil {
		slog.Error("upload: storing object", "err", err)
		writeErr(w, http.StatusBadGateway, "could not store image")
		return
	}
	img := db.Image{ID: id, S3Key: key, Filename: sanitizeFilename(hdr), ContentType: ctype, SizeBytes: int64(len(data))}
	if err := s.Repo.Insert(r.Context(), img); err != nil {
		slog.Error("upload: inserting row", "err", err)
		writeErr(w, http.StatusInternalServerError, "could not record image")
		return
	}
	queued := true
	if err := s.Queue.Enqueue(r.Context(), queue.Job{ImageID: id.String()}); err != nil {
		// The image is stored and recorded as pending; POST /admin/reindex picks it up later.
		slog.Error("upload: enqueue failed, image stays pending", "image_id", id, "err", err)
		queued = false
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"id": id.String(), "status": db.StatusPending, "queued": queued})
}

func readAll(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, fmt.Errorf("reading upload: %w", err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("upload exceeds %d bytes", limit)
	}
	return data, nil
}

func sanitizeFilename(h *multipart.FileHeader) string {
	name := h.Filename
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	if len(name) > 255 {
		name = name[:255]
	}
	return strings.ToValidUTF8(name, "")
}

func (s *Server) getImage(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid image id")
		return
	}
	img, err := s.Repo.Get(r.Context(), id)
	if errors.Is(err, db.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "image not found")
		return
	}
	if err != nil {
		slog.Error("getImage", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	out, err := s.toJSON(r.Context(), img, 0)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "could not sign URL")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) toJSON(ctx context.Context, img db.Image, score float32) (imageJSON, error) {
	url, err := s.Blobs.PresignGet(ctx, img.S3Key, s.PresignTTL)
	if err != nil {
		return imageJSON{}, err
	}
	return imageJSON{ID: img.ID.String(), Filename: img.Filename, ContentType: img.ContentType,
		Status: img.Status, Error: img.Error, URL: url, Score: score}, nil
}

// search handles GET /search?q=...&limit=N.
func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeErr(w, http.StatusBadRequest, "query parameter q is required")
		return
	}
	if utf8.RuneCountInString(q) > maxQueryRunes {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("q longer than %d characters", maxQueryRunes))
		return
	}
	limit := defaultLimit
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxLimit {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("limit must be between 1 and %d", maxLimit))
			return
		}
		limit = n
	}

	emb, err := s.Embedder.EmbedText(r.Context(), q)
	if errors.Is(err, embedding.ErrInvalidInput) {
		writeErr(w, http.StatusBadRequest, "query could not be processed")
		return
	}
	if err != nil {
		slog.Error("search: embedding", "err", err)
		writeErr(w, http.StatusBadGateway, "embedding service unavailable")
		return
	}
	if emb.Model != s.Model {
		slog.Error("search: sidecar model differs from the indexed model", "sidecar", emb.Model, "expected", s.Model)
		writeErr(w, http.StatusServiceUnavailable, "embedding model changed; restart the API and re-index")
		return
	}
	hits, err := s.Vectors.Search(r.Context(), emb.Embedding, limit, s.Model)
	if err != nil {
		slog.Error("search: qdrant", "err", err)
		writeErr(w, http.StatusBadGateway, "vector search unavailable")
		return
	}

	ids := make([]uuid.UUID, 0, len(hits))
	for _, h := range hits {
		if id, err := uuid.Parse(h.ID); err == nil {
			ids = append(ids, id)
		}
	}
	rows, err := s.Repo.GetMany(r.Context(), ids)
	if err != nil {
		slog.Error("search: loading rows", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	results := make([]imageJSON, 0, len(hits))
	for _, h := range hits { // keep Qdrant's ranking
		id, err := uuid.Parse(h.ID)
		if err != nil {
			continue
		}
		img, ok := rows[id]
		if !ok {
			continue // vector without a database row (deleted/orphaned) -> not shown
		}
		item, err := s.toJSON(r.Context(), img, h.Score)
		if err != nil {
			slog.Error("search: presign", "err", err)
			writeErr(w, http.StatusBadGateway, "could not sign URL")
			return
		}
		item.Status, item.Error = "", "" // not relevant for search results
		results = append(results, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"query": q, "model": s.Model, "results": results})
}

// reindex enqueues jobs. scope=unindexed (default): pending+failed images. scope=all: every image,
// forced (use after a model change).
func (s *Server) reindex(w http.ResponseWriter, r *http.Request) {
	scope := r.URL.Query().Get("scope")
	if scope == "" {
		scope = "unindexed"
	}
	if scope != "unindexed" && scope != "all" {
		writeErr(w, http.StatusBadRequest, `scope must be "unindexed" or "all"`)
		return
	}
	force := scope == "all"
	enqueued, err := EnqueueAll(r.Context(), s.Repo, s.Queue, !force, force)
	if err != nil {
		slog.Error("reindex", "err", err, "enqueued", enqueued)
		writeErr(w, http.StatusBadGateway, fmt.Sprintf("stopped after enqueueing %d jobs: %v", enqueued, err))
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"enqueued": enqueued, "scope": scope})
}

func (s *Server) stats(w http.ResponseWriter, r *http.Request) {
	st, err := s.Repo.Stats(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// EnqueueAll pages through the images and enqueues one job each; returns the number enqueued.
func EnqueueAll(ctx context.Context, repo interface {
	ListIDs(ctx context.Context, onlyUnindexed bool, after uuid.UUID, limit int) ([]uuid.UUID, error)
}, q Enqueuer, onlyUnindexed, force bool) (int, error) {
	var after uuid.UUID
	total := 0
	for {
		ids, err := repo.ListIDs(ctx, onlyUnindexed, after, 500)
		if err != nil {
			return total, err
		}
		if len(ids) == 0 {
			return total, nil
		}
		for _, id := range ids {
			if err := q.Enqueue(ctx, queue.Job{ImageID: id.String(), Force: force}); err != nil {
				return total, err
			}
			total++
		}
		after = ids[len(ids)-1]
	}
}
