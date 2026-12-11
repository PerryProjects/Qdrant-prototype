package service_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/perryprojects/qdrant-prototype/internal/config"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/infra/qdrant"
	"github.com/perryprojects/qdrant-prototype/internal/logging"
	"github.com/perryprojects/qdrant-prototype/internal/service"
)

// tpl is a fake of everything the template search and indexer talk to.
type tpl struct {
	mu        sync.Mutex
	rows      map[uuid.UUID]domain.EmailTemplate
	blobs     map[string][]byte
	docModel  string
	docErr    error
	badText   string // EmbedDocuments refuses this text
	hits      []domain.VectorHit
	lastQuery qdrant.TemplateQuery
	points    []domain.TemplatePoint
	failed    map[uuid.UUID]string
	imageSeen [][]byte
	stored    map[string]domain.TemplatePoint // TemplatePoints
	near      []domain.TemplateMatch          // TemplateNeighbours
	nearSrc   domain.TemplatePoint
	groups    []domain.TemplateGroup
	saved     []domain.TemplateAnalysis
	examples  []string               // RecommendTemplates
	payloads  []domain.TemplatePoint // SetTemplatePayloads
}

func newTpl() *tpl {
	return &tpl{rows: map[uuid.UUID]domain.EmailTemplate{}, blobs: map[string][]byte{}, docModel: "bge",
		failed: map[uuid.UUID]string{}}
}

func (f *tpl) EmbedDocuments(_ context.Context, texts []string) (domain.EmbeddingBatch, error) {
	if f.docErr != nil {
		return domain.EmbeddingBatch{}, f.docErr
	}
	b := domain.EmbeddingBatch{Model: f.docModel}
	for _, t := range texts {
		if f.badText != "" && strings.Contains(t, f.badText) {
			b.Items = append(b.Items, domain.EmbeddingItem{Err: fmt.Errorf("%w: refused", domain.ErrPermanent)})
			continue
		}
		b.Items = append(b.Items, domain.EmbeddingItem{Vector: []float32{0, 1, 0}})
	}
	return b, nil
}

func (f *tpl) EmbedImages(_ context.Context, images [][]byte) (domain.EmbeddingBatch, error) {
	f.mu.Lock()
	f.imageSeen = append(f.imageSeen, images...)
	f.mu.Unlock()
	b := domain.EmbeddingBatch{Model: "m1"}
	for range images {
		b.Items = append(b.Items, domain.EmbeddingItem{Vector: []float32{1, 0}})
	}
	return b, nil
}

func (f *tpl) SearchTemplates(_ context.Context, q qdrant.TemplateQuery) ([]domain.VectorHit, error) {
	f.lastQuery = q
	return f.hits, nil
}

func (f *tpl) RecommendTemplates(_ context.Context, ex []string, _, _ string, _ int) ([]domain.VectorHit, error) {
	f.examples = ex
	return f.hits, nil
}

func (f *tpl) TemplateFacets(context.Context, string) (domain.TemplateFacets, error) {
	return domain.TemplateFacets{Years: []domain.FacetValue{{Value: "2025", Count: 3}}}, nil
}

func (f *tpl) SetTemplatePayloads(_ context.Context, points []domain.TemplatePoint) error {
	f.payloads = append(f.payloads, points...)
	return nil
}

func (f *tpl) TemplatePoints(_ context.Context, ids []string) (map[string]domain.TemplatePoint, error) {
	out := map[string]domain.TemplatePoint{}
	for _, id := range ids {
		if p, ok := f.stored[id]; ok {
			out[id] = p
		}
	}
	return out, nil
}

func (f *tpl) TemplateNeighbours(_ context.Context, src domain.TemplatePoint, _ int) ([]domain.TemplateMatch, error) {
	f.nearSrc = src
	return slices.Clone(f.near), nil
}

func (f *tpl) AllTemplatePoints(_ context.Context, _ string) ([]domain.TemplatePoint, error) {
	out := make([]domain.TemplatePoint, 0, len(f.stored))
	for _, p := range f.stored {
		out = append(out, p)
	}
	return out, nil
}

func (f *tpl) ForAnalysis(_ context.Context) ([]domain.EmailTemplate, error) {
	out := make([]domain.EmailTemplate, 0, len(f.rows))
	for _, r := range f.rows {
		out = append(out, r)
	}
	return out, nil
}

func (f *tpl) SaveAnalysis(_ context.Context, groups []domain.TemplateGroup, rows []domain.TemplateAnalysis) error {
	f.groups, f.saved = groups, rows
	return nil
}

func (f *tpl) Groups(_ context.Context) ([]domain.TemplateGroup, error) { return f.groups, nil }

func (f *tpl) GroupMembers(_ context.Context, group, limit, offset int) ([]domain.EmailTemplate, int64, error) {
	var out []domain.EmailTemplate
	for _, r := range f.rows {
		if r.GroupID == group {
			out = append(out, r)
		}
	}
	total := int64(len(out))
	return out[min(offset, len(out)):min(offset+limit, len(out))], total, nil
}

func (f *tpl) Duplicates(_ context.Context, _, _ int) ([][]domain.EmailTemplate, int64, error) {
	var out []domain.EmailTemplate
	for _, r := range f.rows {
		if r.DuplicateGroup != uuid.Nil {
			out = append(out, r)
		}
	}
	return [][]domain.EmailTemplate{out}, 1, nil
}

func (f *tpl) UpsertTemplates(_ context.Context, points []domain.TemplatePoint) error {
	f.points = append(f.points, points...)
	return nil
}

func (f *tpl) GetMany(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]domain.EmailTemplate, error) {
	out := map[uuid.UUID]domain.EmailTemplate{}
	for _, id := range ids {
		if r, ok := f.rows[id]; ok {
			out[id] = r
		}
	}
	return out, nil
}

func (f *tpl) Get(_ context.Context, id uuid.UUID) (domain.EmailTemplate, error) {
	if r, ok := f.rows[id]; ok {
		return r, nil
	}
	return domain.EmailTemplate{}, domain.NewError(domain.KindNotFound, "not_found", "template not found")
}

func (f *tpl) ForIndexing(_ context.Context, after uuid.UUID, limit int, all bool) ([]domain.EmailTemplate, error) {
	var out []domain.EmailTemplate
	for _, r := range f.rows {
		if bytes.Compare(r.ID[:], after[:]) > 0 && (all || r.Status != domain.StatusIndexed) {
			out = append(out, r)
		}
	}
	// IDs in order, as the database returns them.
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if bytes.Compare(out[j].ID[:], out[i].ID[:]) < 0 {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out[:min(limit, len(out))], nil
}

func (f *tpl) SetScreenshotKey(_ context.Context, id uuid.UUID, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.rows[id]
	r.ScreenshotKey = key
	f.rows[id] = r
	return nil
}

func (f *tpl) MarkIndexed(_ context.Context, ids []uuid.UUID, _, _ string) error {
	for _, id := range ids {
		r := f.rows[id]
		r.Status = domain.StatusIndexed
		f.rows[id] = r
	}
	return nil
}

func (f *tpl) MarkFailed(_ context.Context, id uuid.UUID, msg string) error {
	f.failed[id] = msg
	r := f.rows[id]
	r.Status = domain.StatusFailed
	f.rows[id] = r
	return nil
}

func (f *tpl) Put(_ context.Context, key string, r io.Reader, _ int64, _ string) error {
	b, err := io.ReadAll(r)
	f.mu.Lock()
	f.blobs[key] = b
	f.mu.Unlock()
	return err
}

func (f *tpl) PresignGet(_ context.Context, key string, _ time.Duration) (string, error) {
	return "https://s3/" + key, nil
}

// blobStore adapts the fake to the object store interface (its Get is the template lookup's).
type blobStore struct{ *tpl }

func (b blobStore) Get(_ context.Context, key string, _ int64) ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if v, ok := b.blobs[key]; ok {
		return v, nil
	}
	return nil, errors.New("no such object")
}

func templateService(f *tpl) *service.Templates {
	m := newMem()
	images := service.NewSearch(service.SearchDeps{Embedder: m, Vectors: m, Images: m, Blobs: m, Log: logging.Nop(),
		Model: "m1", Translator: m}, config.Search{}, time.Minute)
	m.translations = map[string]string{"dunkles Design": "dark design"}
	return service.NewTemplates(service.TemplateDeps{Docs: f, DocModel: "bge", Vectors: f, Templates: f, Blobs: f,
		Images: images, ImageEmbedder: f, Log: logging.Nop()}, time.Minute)
}

func TestTemplateSearchKeepsTheRankingAndAddsScreenshots(t *testing.T) {
	t.Parallel()
	f := newTpl()
	a, b, gone := uuid.New(), uuid.New(), uuid.New()
	f.rows[a] = domain.EmailTemplate{ID: a, Subject: "A", ScreenshotKey: "templates/a.png"}
	f.rows[b] = domain.EmailTemplate{ID: b, Subject: "B"}
	f.hits = []domain.VectorHit{hit(b, 0.9), hit(gone, 0.8), hit(a, 0.5)}

	res, err := templateService(f).Search(context.Background(), " Black Friday ", 7, false, domain.TemplateFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Query != "Black Friday" || res.Visual || len(res.Hits) != 2 || res.Hits[0].Template.ID != b ||
		res.Hits[1].ScreenshotURL != "https://s3/templates/a.png" || res.Hits[0].ScreenshotURL != "" {
		t.Fatalf("%+v", res)
	}
	if q := f.lastQuery; q.Image != nil || q.TextModel != "bge" || q.Limit != 14 || len(q.Text) != 3 {
		t.Fatalf("a text search must not send an image vector: %+v", q)
	}
}

func TestVisualTemplateSearchAlsoSendsTheTranslatedImageQuery(t *testing.T) {
	t.Parallel()
	f := newTpl()
	if _, err := templateService(
		f,
	).Search(context.Background(), "dunkles Design", 5, true, domain.TemplateFilter{}); err != nil {
		t.Fatal(err)
	}
	if q := f.lastQuery; len(q.Image) != 2 || q.ImageModel != "m1" || len(q.Text) != 3 {
		t.Fatalf("%+v", q)
	}
}

func TestTemplateSearchRefusesBadInputAndAnotherModel(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		query string
		limit int
		setup func(*tpl)
		kind  domain.Kind
	}{
		"empty":         {"  ", 5, nil, domain.KindInvalid},
		"limit":         {"x", 51, nil, domain.KindInvalid},
		"too long":      {strings.Repeat("x", service.MaxQueryRunes+1), 5, nil, domain.KindInvalid},
		"model changed": {"x", 5, func(f *tpl) { f.docModel = "other" }, domain.KindUnavailable},
		"sidecar down":  {"x", 5, func(f *tpl) { f.docErr = domain.ErrBackendDown }, domain.KindUnavailable},
		"refused query": {"bad", 5, func(f *tpl) { f.badText = "bad" }, domain.KindInvalid},
	} {
		f := newTpl()
		if c.setup != nil {
			c.setup(f)
		}
		_, err := templateService(f).Search(context.Background(), c.query, c.limit, false, domain.TemplateFilter{})
		if domain.KindOf(err) != c.kind {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func screenshotPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			if y < w {
				img.Set(x, y, color.RGBA{R: 255, A: 255}) // the top square is red, the rest blue
			} else {
				img.Set(x, y, color.RGBA{B: 255, A: 255})
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestTopOfScreenshotKeepsTheTopSquare(t *testing.T) {
	t.Parallel()
	out, err := service.TopOfScreenshot(screenshotPNG(t, 20, 80))
	if err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 20 || b.Dy() != 20 {
		t.Fatalf("size %v", b)
	}
	if r, _, bl, _ := img.At(10, 19).RGBA(); r < 0xc000 || bl > 0x4000 {
		t.Fatalf("the crop must come from the top: r=%x b=%x", r, bl)
	}
	if _, err = service.TopOfScreenshot([]byte("no image")); err == nil {
		t.Fatal("an undecodable screenshot must fail")
	}
}

func TestTemplateTextPutsTheShortFieldsFirst(t *testing.T) {
	t.Parallel()
	got := service.TemplateText(domain.EmailTemplate{
		Subject: "Sale", Company: "Acme", Categories: []string{"Black Friday", "Discount"}, Body: "Everything 40% off",
	})
	want := "Subject: Sale\nFrom: Acme\nCategories: Black Friday, Discount\nEverything 40% off\n"
	if got != want {
		t.Fatalf("%q", got)
	}
}

func TestIndexCopiesScreenshotsAndFallsBackToTheText(t *testing.T) {
	t.Parallel()
	shot := screenshotPNG(t, 10, 30)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ok.png" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(shot)
	}))
	defer srv.Close()

	f := newTpl()
	copied, stored, broken, refused := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	published := time.Date(2025, 3, 1, 0, 0, 0, 0, time.UTC)
	f.rows[copied] = domain.EmailTemplate{ID: copied, Subject: "one", SourceScreenshot: srv.URL + "/ok.png",
		Company: "Shop", Categories: []string{"Mode"}, PublishedAt: &published}
	f.rows[stored] = domain.EmailTemplate{ID: stored, Subject: "two", ScreenshotKey: "templates/kept.png"}
	f.rows[broken] = domain.EmailTemplate{ID: broken, Subject: "three", SourceScreenshot: srv.URL + "/missing.png"}
	f.rows[refused] = domain.EmailTemplate{ID: refused, Subject: "bad text"}
	f.blobs["templates/kept.png"] = shot
	f.badText = "bad text"

	ix := service.NewTemplateIndexer(service.TemplateIndexerDeps{
		Store: f, Blobs: blobStore{f}, Docs: f, Images: f, Vectors: f, HTTP: srv.Client(), Log: logging.Nop(),
		TextModel: "bge", ImageModel: "m1",
	})
	indexed, failed, err := ix.Index(context.Background(), false)
	if err != nil || indexed != 3 || failed != 1 {
		t.Fatalf("indexed=%d failed=%d err=%v", indexed, failed, err)
	}
	if key := f.rows[copied].ScreenshotKey; key != "templates/"+copied.String()+".png" ||
		!bytes.Equal(f.blobs[key], shot) {
		t.Fatalf("the screenshot must be copied into the object store: %q", key)
	}
	byID := map[string]domain.TemplatePoint{}
	for _, p := range f.points {
		byID[p.ID] = p
	}
	if byID[copied.String()].Image == nil || byID[stored.String()].Image == nil {
		t.Fatal("templates with a screenshot need an image vector")
	}
	if p := byID[copied.String()]; p.Company != "Shop" || p.Year != 2025 ||
		!slices.Equal(p.Categories, []string{"Mode"}) {
		t.Fatalf("a point carries the filter fields: %+v", p)
	}
	if len(f.payloads) != len(f.rows) {
		t.Fatalf("the run ends by writing the filter fields of every template: %d", len(f.payloads))
	}
	if p, ok := byID[broken.String()]; !ok || p.Image != nil || p.Text == nil {
		t.Fatalf("a missing screenshot leaves a text-only point: %+v", p)
	}
	if _, ok := f.failed[refused]; !ok || f.rows[refused].Status != domain.StatusFailed {
		t.Fatal("a refused text marks the template failed")
	}
	// A second run has nothing left but the failed one, and it fails again without touching the others.
	f.points = nil
	if indexed, failed, err = ix.Index(context.Background(), false); err != nil || indexed != 0 || failed != 1 {
		t.Fatalf("second run: indexed=%d failed=%d err=%v", indexed, failed, err)
	}
}

func TestTemplateSearchFoldsNearDuplicatesAndPassesTheFilter(t *testing.T) {
	t.Parallel()
	f := newTpl()
	group := uuid.New()
	a, a2, a3, b, c := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	for _, r := range []domain.EmailTemplate{
		{ID: a, DuplicateGroup: group}, {ID: a2, DuplicateGroup: group}, {ID: a3, DuplicateGroup: group}, {ID: b},
		{ID: c},
	} {
		f.rows[r.ID] = r
	}
	f.hits = []domain.VectorHit{hit(a2, 0.9), hit(b, 0.8), hit(a, 0.7), hit(c, 0.6), hit(a3, 0.5)}
	filter := domain.TemplateFilter{Categories: []string{"Mode"}, Company: "Zalando", YearFrom: 2024}

	res, err := templateService(f).Search(context.Background(), "x", 2, false, filter)
	if err != nil {
		t.Fatal(err)
	}
	// a2 stands for its group; a and a3 count as its variants even beyond the limit; c does not fit.
	if len(res.Hits) != 2 || res.Hits[0].Template.ID != a2 || res.Hits[0].Variants != 2 ||
		res.Hits[1].Template.ID != b {
		t.Fatalf("%+v", res.Hits)
	}
	if q := f.lastQuery; !slices.Equal(q.Filter.Categories, filter.Categories) || q.Filter.Company != "Zalando" ||
		q.Filter.YearFrom != 2024 || q.Limit != 4 {
		t.Fatalf("%+v", q)
	}
}

func TestTemplateSearchByImageCutsTallScreenshots(t *testing.T) {
	t.Parallel()
	f := newTpl()
	s := templateService(f)
	if _, err := s.SearchByImage(
		context.Background(),
		screenshotPNG(t, 20, 80),
		5,
		domain.TemplateFilter{},
	); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SearchByImage(
		context.Background(),
		screenshotPNG(t, 40, 30),
		5,
		domain.TemplateFilter{},
	); err != nil {
		t.Fatal(err)
	}
	if len(f.imageSeen) != 2 {
		t.Fatalf("embedded %d pictures", len(f.imageSeen))
	}
	tall, _, err := image.DecodeConfig(bytes.NewReader(f.imageSeen[0]))
	if err != nil || tall.Width != tall.Height {
		t.Fatalf("a tall screenshot must be cut to its top square: %+v %v", tall, err)
	}
	wide, _, err := image.DecodeConfig(bytes.NewReader(f.imageSeen[1]))
	if err != nil || wide.Width != 40 || wide.Height != 30 {
		t.Fatalf("a wide picture must stay as it is: %+v %v", wide, err)
	}
	if q := f.lastQuery; q.Text != nil || len(q.Image) != 2 || q.ImageModel != "m1" {
		t.Fatalf("a picture search must use the screenshot vector only: %+v", q)
	}
	_, err = s.SearchByImage(context.Background(), []byte("no image"), 5, domain.TemplateFilter{})
	if domain.KindOf(err) != domain.KindUnsupported {
		t.Fatalf("%v", err)
	}
}

func TestTemplateRecommendationsLeaveOutTheExamplesAndTheirVariants(t *testing.T) {
	t.Parallel()
	f := newTpl()
	group := uuid.New()
	ex, twin, other := uuid.New(), uuid.New(), uuid.New()
	pending := uuid.New()
	f.rows[pending] = domain.EmailTemplate{ID: pending}
	f.rows[ex] = domain.EmailTemplate{ID: ex, DuplicateGroup: group, Status: domain.StatusIndexed}
	f.rows[twin] = domain.EmailTemplate{ID: twin, DuplicateGroup: group}
	f.rows[other] = domain.EmailTemplate{ID: other}
	f.hits = []domain.VectorHit{hit(twin, 0.99), hit(other, 0.7)}

	hits, err := templateService(f).Recommend(context.Background(), []uuid.UUID{ex, pending, uuid.New()}, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].Template.ID != other || !slices.Equal(f.examples, []string{ex.String()}) {
		t.Fatalf("%+v %v", hits, f.examples)
	}
	if hits, err = templateService(f).Recommend(context.Background(), nil, 5); err != nil || len(hits) != 0 {
		t.Fatalf("%v %v", hits, err)
	}
}
