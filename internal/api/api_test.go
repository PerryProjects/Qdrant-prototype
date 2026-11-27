package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/perryprojects/qdrant-prototype/internal/api"
	"github.com/perryprojects/qdrant-prototype/internal/db"
	"github.com/perryprojects/qdrant-prototype/internal/embedding"
	"github.com/perryprojects/qdrant-prototype/internal/qdrant"
	"github.com/perryprojects/qdrant-prototype/internal/queue"
)

type mem struct {
	rows    map[uuid.UUID]db.Image
	jobs    []queue.Job
	putKeys []string
	hits    []qdrant.Hit
	lastLim int
	lastMod string

	enqueueErr error
	embedErr   error
	embedModel string
}

func (m *mem) Insert(_ context.Context, im db.Image) error { m.rows[im.ID] = im; return nil }
func (m *mem) Get(_ context.Context, id uuid.UUID) (db.Image, error) {
	im, ok := m.rows[id]
	if !ok {
		return im, db.ErrNotFound
	}
	return im, nil
}
func (m *mem) GetMany(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]db.Image, error) {
	out := map[uuid.UUID]db.Image{}
	for _, id := range ids {
		if im, ok := m.rows[id]; ok {
			out[id] = im
		}
	}
	return out, nil
}
func (m *mem) ListIDs(_ context.Context, only bool, after uuid.UUID, limit int) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	for id, im := range m.rows {
		if (!only || im.Status != db.StatusIndexed) && id.String() > after.String() {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i].String() < ids[j].String() }) // like ORDER BY id
	if len(ids) > limit {
		ids = ids[:limit]
	}
	return ids, nil
}
func (m *mem) Stats(context.Context) (map[string]int, error) {
	return map[string]int{"pending": len(m.rows)}, nil
}
func (m *mem) Ping(context.Context) error { return nil }

func (m *mem) Put(_ context.Context, key string, r io.Reader, _ int64, _ string) error {
	m.putKeys = append(m.putKeys, key)
	return nil
}
func (m *mem) PresignGet(_ context.Context, key string, _ time.Duration) (string, error) {
	return "https://s3.example/" + key + "?sig=x", nil
}
func (m *mem) EmbedText(context.Context, string) (embedding.Result, error) {
	if m.embedErr != nil {
		return embedding.Result{}, m.embedErr
	}
	model := m.embedModel
	if model == "" {
		model = "m1"
	}
	return embedding.Result{Model: model, Dim: 2, Embedding: []float32{1, 0}}, nil
}
func (m *mem) Search(_ context.Context, _ []float32, limit int, model string) ([]qdrant.Hit, error) {
	m.lastLim, m.lastMod = limit, model
	return m.hits, nil
}
func (m *mem) Enqueue(_ context.Context, j queue.Job) error {
	if m.enqueueErr != nil {
		return m.enqueueErr
	}
	m.jobs = append(m.jobs, j)
	return nil
}

func newServer(m *mem, adminToken string) http.Handler {
	return (&api.Server{Repo: m, Blobs: m, Embedder: m, Vectors: m, Queue: m, Model: "m1",
		PresignTTL: time.Minute, MaxUpload: 1 << 20, AdminToken: adminToken}).Handler()
}

func newMem() *mem { return &mem{rows: map[uuid.UUID]db.Image{}} }

func do(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func hit(id uuid.UUID, score float32) qdrant.Hit {
	h := qdrant.Hit{ID: id.String(), Score: score}
	h.Payload.ImageID, h.Payload.Model = id.String(), "m1"
	return h
}

func TestSearchKeepsRankingSkipsOrphansAndSignsURLs(t *testing.T) {
	m := newMem()
	a, b, orphan := uuid.New(), uuid.New(), uuid.New()
	m.rows[a] = db.Image{ID: a, S3Key: "images/a", Filename: "a.jpg"}
	m.rows[b] = db.Image{ID: b, S3Key: "images/b", Filename: "b.jpg"}
	m.hits = []qdrant.Hit{hit(b, 0.9), hit(orphan, 0.8), hit(a, 0.5)}

	rec := do(newServer(m, ""), httptest.NewRequest("GET", "/search?q=hund+am+strand&limit=5", nil))
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var resp struct {
		Results []struct {
			ID, Filename, URL string
			Score             float32
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Results) != 2 || resp.Results[0].ID != b.String() || resp.Results[1].ID != a.String() {
		t.Fatalf("results: %+v", resp.Results)
	}
	if !strings.HasPrefix(resp.Results[0].URL, "https://s3.example/images/b") || resp.Results[0].Score != 0.9 {
		t.Fatalf("url/score: %+v", resp.Results[0])
	}
	if m.lastLim != 5 || m.lastMod != "m1" {
		t.Fatalf("qdrant called with limit=%d model=%q", m.lastLim, m.lastMod)
	}
}

func TestSearchValidation(t *testing.T) {
	h := newServer(newMem(), "")
	for _, tc := range []struct {
		url  string
		code int
	}{
		{"/search", 400},
		{"/search?q=%20%20", 400},
		{"/search?q=" + strings.Repeat("x", 501), 400},
		{"/search?q=a&limit=0", 400},
		{"/search?q=a&limit=51", 400},
		{"/search?q=a&limit=abc", 400},
		{"/search?q=a", 200},
	} {
		if rec := do(h, httptest.NewRequest("GET", tc.url, nil)); rec.Code != tc.code {
			t.Errorf("%s: status %d, want %d", tc.url[:min(len(tc.url), 30)], rec.Code, tc.code)
		}
	}
}

func TestSearchUpstreamFailures(t *testing.T) {
	m := newMem()
	m.embedErr = errors.New("sidecar down")
	if rec := do(newServer(m, ""), httptest.NewRequest("GET", "/search?q=a", nil)); rec.Code != 502 {
		t.Errorf("embedder down: %d, want 502", rec.Code)
	}
	m = newMem()
	m.embedModel = "other-model"
	if rec := do(newServer(m, ""), httptest.NewRequest("GET", "/search?q=a", nil)); rec.Code != 503 {
		t.Errorf("model changed: %d, want 503", rec.Code)
	}
}

func multipartReq(t *testing.T, field, filename string, content []byte) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	hdr := textproto.MIMEHeader{}
	hdr.Set("Content-Disposition", `form-data; name="`+field+`"; filename="`+filename+`"`)
	hdr.Set("Content-Type", "text/plain") // lying client; the server must sniff
	part, _ := w.CreatePart(hdr)
	_, _ = part.Write(content)
	_ = w.Close()
	req := httptest.NewRequest("POST", "/images", &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	return req
}

func pngBytes() []byte {
	var b bytes.Buffer
	_ = png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 4, 4)))
	return b.Bytes()
}

func TestUploadStoresRecordsAndEnqueues(t *testing.T) {
	m := newMem()
	rec := do(newServer(m, ""), multipartReq(t, "file", `..\evil/../cat.png`, pngBytes()))
	if rec.Code != 202 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var resp struct {
		ID     string
		Queued bool
		Status string
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	id := uuid.MustParse(resp.ID)
	row := m.rows[id]
	if row.ContentType != "image/png" || row.Filename != "cat.png" || row.S3Key != "images/"+resp.ID || row.Status != "" && row.Status != db.StatusPending {
		t.Fatalf("row: %+v", row)
	}
	if len(m.putKeys) != 1 || m.putKeys[0] != row.S3Key || !resp.Queued || len(m.jobs) != 1 || m.jobs[0].ImageID != resp.ID {
		t.Fatalf("put=%v queued=%v jobs=%v", m.putKeys, resp.Queued, m.jobs)
	}
}

func TestUploadRejectsNonImagesAndOversize(t *testing.T) {
	h := newServer(newMem(), "")
	if rec := do(h, multipartReq(t, "file", "x.png", []byte("<html>not an image</html>"))); rec.Code != 415 {
		t.Errorf("non-image: %d, want 415", rec.Code)
	}
	if rec := do(h, multipartReq(t, "wrongfield", "x.png", pngBytes())); rec.Code != 400 {
		t.Errorf("wrong field: %d, want 400", rec.Code)
	}
	big := append(pngBytes(), make([]byte, 2<<20)...)
	if rec := do(h, multipartReq(t, "file", "big.png", big)); rec.Code != 413 {
		t.Errorf("oversize: %d, want 413", rec.Code)
	}
}

func TestUploadSurvivesQueueOutage(t *testing.T) {
	m := newMem()
	m.enqueueErr = errors.New("rabbit down")
	rec := do(newServer(m, ""), multipartReq(t, "file", "a.png", pngBytes()))
	if rec.Code != 202 || !strings.Contains(rec.Body.String(), `"queued":false`) || len(m.rows) != 1 {
		t.Fatalf("status %d body %s rows %d", rec.Code, rec.Body, len(m.rows))
	}
}

func TestAdminAuthAndReindex(t *testing.T) {
	m := newMem()
	idA, idB := uuid.New(), uuid.New()
	m.rows[idA] = db.Image{ID: idA, Status: db.StatusPending}
	m.rows[idB] = db.Image{ID: idB, Status: db.StatusIndexed}

	disabled := newServer(m, "")
	if rec := do(disabled, httptest.NewRequest("POST", "/admin/reindex", nil)); rec.Code != 404 {
		t.Errorf("no token configured: %d, want 404", rec.Code)
	}
	h := newServer(m, "secret")
	if rec := do(h, httptest.NewRequest("POST", "/admin/reindex", nil)); rec.Code != 401 {
		t.Errorf("no auth header: %d, want 401", rec.Code)
	}
	req := httptest.NewRequest("POST", "/admin/reindex", nil)
	req.Header.Set("Authorization", "Bearer wrong")
	if rec := do(h, req); rec.Code != 401 {
		t.Errorf("wrong token: %d, want 401", rec.Code)
	}

	req = httptest.NewRequest("POST", "/admin/reindex", nil)
	req.Header.Set("Authorization", "Bearer secret")
	if rec := do(h, req); rec.Code != 202 || len(m.jobs) != 1 || m.jobs[0].ImageID != idA.String() || m.jobs[0].Force {
		t.Fatalf("unindexed scope: %d jobs=%v", rec.Code, m.jobs)
	}
	m.jobs = nil
	req = httptest.NewRequest("POST", "/admin/reindex?scope=all", nil)
	req.Header.Set("Authorization", "Bearer secret")
	if rec := do(h, req); rec.Code != 202 || len(m.jobs) != 2 || !m.jobs[0].Force {
		t.Fatalf("all scope: %d jobs=%v", rec.Code, m.jobs)
	}
	req = httptest.NewRequest("POST", "/admin/reindex?scope=bogus", nil)
	req.Header.Set("Authorization", "Bearer secret")
	if rec := do(h, req); rec.Code != 400 {
		t.Errorf("bad scope: %d, want 400", rec.Code)
	}
}

func TestGetImage(t *testing.T) {
	m := newMem()
	id := uuid.New()
	m.rows[id] = db.Image{ID: id, S3Key: "images/x", Status: db.StatusFailed, Error: "bad"}
	h := newServer(m, "")
	if rec := do(h, httptest.NewRequest("GET", "/images/"+id.String(), nil)); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"status":"failed"`) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if rec := do(h, httptest.NewRequest("GET", "/images/"+uuid.NewString(), nil)); rec.Code != 404 {
		t.Errorf("unknown: %d", rec.Code)
	}
	if rec := do(h, httptest.NewRequest("GET", "/images/nope", nil)); rec.Code != 400 {
		t.Errorf("invalid id: %d", rec.Code)
	}
}
