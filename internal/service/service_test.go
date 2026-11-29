package service_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"io"
	"iter"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/perryprojects/qdrant-prototype/internal/config"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/infra/embedding"
	"github.com/perryprojects/qdrant-prototype/internal/logging"
	"github.com/perryprojects/qdrant-prototype/internal/service"
)

// mem implements every collaborator of the services.
type mem struct {
	mu   sync.Mutex
	rows map[uuid.UUID]domain.Image

	blobs      map[string][]byte
	putErr     error
	insertErr  error
	enqueueErr error
	jobs       []job

	hits        []domain.VectorHit
	lastLimit   int
	lastScope   domain.VectorScope
	lastQuery   []float32
	recommended []string
	stored      map[string][]float32
	embedCalls  atomic.Int32
	embedErr    error
	embedModel  string
	embedded    []string // the texts the sidecar was asked to embed

	stuck    []uuid.UUID // what ClaimStuck hands out (once)
	released []uuid.UUID

	translations   map[string]string
	translateErr   error
	translateCalls atomic.Int32
}

type job struct {
	id    uuid.UUID
	force bool
}

// me is the signed-in user of the tests. Rows the tests add without an owner belong to me (see own).
func me() uuid.UUID { return uuid.MustParse("00000000-0000-0000-0000-0000000000aa") }

// own fills in me as the owner of a row that has none.
func own(im domain.Image) domain.Image {
	if im.OwnerID == nil {
		id := me()
		im.OwnerID = &id
	}
	return im
}

func newMem() *mem { return &mem{rows: map[uuid.UUID]domain.Image{}, blobs: map[string][]byte{}} }

func (m *mem) Insert(_ context.Context, im domain.Image) error {
	if m.insertErr != nil {
		return m.insertErr
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	im.Status = domain.StatusPending
	m.rows[im.ID] = im
	return nil
}
func (m *mem) Get(_ context.Context, id uuid.UUID) (domain.Image, error) {
	if im, ok := m.rows[id]; ok {
		return own(im), nil
	}
	return domain.Image{}, domain.NewError(domain.KindNotFound, "not_found", "image not found")
}
func (m *mem) GetMany(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]domain.Image, error) {
	out := map[uuid.UUID]domain.Image{}
	for _, id := range ids {
		if im, ok := m.rows[id]; ok {
			out[id] = own(im)
		}
	}
	return out, nil
}
func (m *mem) List(_ context.Context, owner uuid.UUID, _ int, _ string) ([]domain.Image, string, error) {
	var out []domain.Image
	for _, im := range m.rows {
		if im = own(im); *im.OwnerID == owner {
			out = append(out, im)
		}
	}
	return out, "next-cursor", nil
}
func (m *mem) IDs(_ context.Context, onlyUnindexed bool) iter.Seq2[uuid.UUID, error] {
	return func(yield func(uuid.UUID, error) bool) {
		for id, im := range m.rows {
			if onlyUnindexed && im.Status == domain.StatusIndexed {
				continue
			}
			if !yield(id, nil) {
				return
			}
		}
	}
}
func (m *mem) Stats(context.Context) (map[domain.ImageStatus]int, error) {
	return map[domain.ImageStatus]int{
		domain.StatusPending: len(m.rows), domain.StatusIndexed: 0, domain.StatusFailed: 0,
	}, nil
}
func (m *mem) ClaimStuck(context.Context, time.Time, time.Time, int) ([]uuid.UUID, error) {
	ids := m.stuck
	m.stuck = nil
	return ids, nil
}

func (m *mem) ReleaseClaim(_ context.Context, ids []uuid.UUID) error {
	m.released = append(m.released, ids...)
	return nil
}

func (m *mem) Put(_ context.Context, key string, r io.Reader, size int64, _ string) error {
	if m.putErr != nil {
		return m.putErr
	}
	b, _ := io.ReadAll(r)
	if int64(len(b)) != size {
		return errors.New("size mismatch: the full content must be streamed")
	}
	m.blobs[key] = b
	return nil
}
func (m *mem) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.blobs, key)
	return nil
}
func (m *mem) PresignGet(_ context.Context, key string, _ time.Duration) (string, error) {
	return "https://s3.example/" + key + "?sig=x", nil
}
func (m *mem) EnqueueImage(_ context.Context, id uuid.UUID, force bool) error {
	if m.enqueueErr != nil {
		return m.enqueueErr
	}
	m.jobs = append(m.jobs, job{id, force})
	return nil
}
func (m *mem) Translate(_ context.Context, text string) (string, error) {
	m.translateCalls.Add(1)
	if m.translateErr != nil {
		return "", m.translateErr
	}
	if en, ok := m.translations[text]; ok {
		return en, nil
	}
	return text, nil
}
func (m *mem) EmbedText(_ context.Context, text string) (domain.Embedding, error) {
	m.embedCalls.Add(1)
	m.mu.Lock()
	m.embedded = append(m.embedded, text)
	m.mu.Unlock()
	if m.embedErr != nil {
		return domain.Embedding{}, m.embedErr
	}
	model := m.embedModel
	if model == "" {
		model = "m1"
	}
	return domain.Embedding{Model: model, Vector: []float32{1, 0}}, nil
}
func (m *mem) Search(
	_ context.Context,
	vector []float32,
	limit int,
	scope domain.VectorScope,
) ([]domain.VectorHit, error) {
	m.lastLimit, m.lastScope, m.lastQuery = limit, scope, vector
	return m.hits, nil
}
func (m *mem) Recommend(
	_ context.Context,
	positive []string,
	limit int,
	scope domain.VectorScope,
) ([]domain.VectorHit, error) {
	m.lastLimit, m.lastScope, m.recommended = limit, scope, positive
	return m.hits, nil
}
func (m *mem) Vectors(_ context.Context, ids []string) (map[string][]float32, error) {
	out := map[string][]float32{}
	for _, id := range ids {
		if v, ok := m.stored[id]; ok {
			out[id] = v
		}
	}
	return out, nil
}

func pngBytes() []byte {
	var b bytes.Buffer
	_ = png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 8, 8)))
	return b.Bytes()
}

func imageService(m *mem, maxUpload int64) *service.Images {
	return service.NewImages(service.ImageDeps{Repo: m, Blobs: m, Queue: m, Log: logging.Nop()}, time.Minute, maxUpload)
}

func upload(t *testing.T, s *service.Images, data []byte) (service.UploadResult, error) {
	t.Helper()
	return s.Upload(
		context.Background(),
		service.UploadInput{
			OwnerID:  me(),
			Filename: "cat.png",
			Size:     int64(len(data)),
			Content:  bytes.NewReader(data),
		},
	)
}

func TestUploadStreamsRecordsAndEnqueues(t *testing.T) {
	t.Parallel()
	m := newMem()
	data := pngBytes()
	owner := uuid.New()
	res, err := imageService(
		m,
		25<<20,
	).Upload(context.Background(), service.UploadInput{OwnerID: owner, Filename: "cat.png", Size: int64(len(data)), Content: bytes.NewReader(data)})
	if err != nil || !res.Queued {
		t.Fatalf("%+v, %v", res, err)
	}
	row := m.rows[res.ID]
	if row.ContentType != "image/png" || row.S3Key != "images/"+res.ID.String() || row.OwnerID == nil ||
		*row.OwnerID != owner ||
		row.SizeBytes != int64(len(data)) {
		t.Fatalf("row: %+v", row)
	}
	if !bytes.Equal(m.blobs[row.S3Key], data) {
		t.Fatal("the stored object must be the complete original (sniffing must not consume the stream)")
	}
	if len(m.jobs) != 1 || m.jobs[0].id != res.ID || m.jobs[0].force {
		t.Fatalf("jobs: %+v", m.jobs)
	}
}

func TestUploadRejections(t *testing.T) {
	t.Parallel()
	s := imageService(newMem(), 1024)
	for name, tc := range map[string]struct {
		data []byte
		kind domain.Kind
	}{
		"not an image": {bytes.Repeat([]byte("<html>"), 10), domain.KindUnsupported},
		"too large":    {append(pngBytes(), make([]byte, 2048)...), domain.KindTooLarge},
		"empty":        {nil, domain.KindInvalid},
	} {
		if _, err := upload(t, s, tc.data); domain.KindOf(err) != tc.kind {
			t.Errorf("%s: kind %v, want %v (%v)", name, domain.KindOf(err), tc.kind, err)
		}
	}
}

func TestUploadFailureModes(t *testing.T) {
	t.Parallel()
	m := newMem()
	m.putErr = errors.New("s3 down")
	if _, err := upload(
		t,
		imageService(m, 25<<20),
		pngBytes(),
	); domain.KindOf(err) != domain.KindUnavailable ||
		len(m.rows) != 0 {
		t.Fatalf("storage failure: %v rows=%d", err, len(m.rows))
	}
	m = newMem()
	m.enqueueErr = errors.New("rabbit down")
	res, err := upload(t, imageService(m, 25<<20), pngBytes())
	if err != nil || res.Queued || len(m.rows) != 1 {
		t.Fatalf("queue outage must not fail the upload: %+v %v rows=%d", res, err, len(m.rows))
	}
}

func TestListAndGetAddPresignedURLs(t *testing.T) {
	t.Parallel()
	m := newMem()
	res, _ := upload(t, imageService(m, 25<<20), pngBytes())
	s := imageService(m, 25<<20)
	v, err := s.Get(context.Background(), me(), res.ID)
	if err != nil || v.URL == "" || v.ID != res.ID {
		t.Fatalf("%+v %v", v, err)
	}
	items, next, err := s.List(context.Background(), me(), 10, "")
	if err != nil || len(items) != 1 || items[0].URL == "" || next != "next-cursor" {
		t.Fatalf("%+v %q %v", items, next, err)
	}
	if _, err = s.Get(context.Background(), me(), uuid.New()); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
}

func hit(id uuid.UUID, score float32) domain.VectorHit {
	h := domain.VectorHit{ID: id.String(), Score: score}
	return h
}

func searchService(m *mem, cfg config.Search) *service.Search {
	return service.NewSearch(
		service.SearchDeps{Embedder: m, Vectors: m, Images: m, Blobs: m, Log: logging.Nop(), Model: "m1"},
		cfg, time.Minute)
}

func TestSearchKeepsRankingSkipsOrphans(t *testing.T) {
	t.Parallel()
	m := newMem()
	a, b, orphan := uuid.New(), uuid.New(), uuid.New()
	m.rows[a] = domain.Image{ID: a, S3Key: "images/a", Filename: "a.jpg", Status: domain.StatusIndexed}
	m.rows[b] = domain.Image{ID: b, S3Key: "images/b", Filename: "b.jpg", Status: domain.StatusIndexed}
	m.hits = []domain.VectorHit{hit(b, 0.9), hit(orphan, 0.8), hit(a, 0.5)}

	res, err := searchService(m, config.Search{}).Search(context.Background(), me(), "  hund am strand ", 5)
	if err != nil {
		t.Fatal(err)
	}
	if res.Query != "hund am strand" || res.Model != "m1" || len(res.Hits) != 2 || res.Hits[0].ID != b ||
		res.Hits[1].ID != a {
		t.Fatalf("%+v", res)
	}
	if res.Hits[0].Score != 0.9 || res.Hits[0].URL == "" {
		t.Fatalf("score/url: %+v", res.Hits[0])
	}
	if m.lastLimit != 5 || m.lastScope != (domain.VectorScope{Model: "m1", Owner: me().String()}) {
		t.Fatalf("vector store called with limit=%d scope=%+v", m.lastLimit, m.lastScope)
	}
}

func TestSearchValidationAndUpstreamFailures(t *testing.T) {
	t.Parallel()
	m := newMem()
	s := searchService(m, config.Search{})
	for name, tc := range map[string]struct {
		q     string
		limit int
	}{"empty": {" ", 5}, "long": {string(make([]rune, 501)), 5}, "limit 0": {"x", 0}, "limit 51": {"x", 51}} {
		if _, err := s.Search(context.Background(), me(), tc.q, tc.limit); domain.KindOf(err) != domain.KindInvalid {
			t.Errorf("%s: %v", name, err)
		}
	}
	m.embedErr = errors.New("sidecar down")
	if _, err := s.Search(context.Background(), me(), "x", 5); domain.KindOf(err) != domain.KindUnavailable {
		t.Errorf("embedder down: %v", err)
	}
	m.embedErr = embedding.ErrInvalidInput
	if _, err := s.Search(context.Background(), me(), "x", 5); domain.KindOf(err) != domain.KindInvalid {
		t.Errorf("rejected query: %v", err)
	}
	m.embedErr, m.embedModel = nil, "other-model"
	if _, err := s.Search(context.Background(), me(), "x", 5); domain.KindOf(err) != domain.KindUnavailable {
		t.Errorf("model changed: %v", err)
	}
}

func TestReindexScopes(t *testing.T) {
	t.Parallel()
	m := newMem()
	pending, indexed := uuid.New(), uuid.New()
	m.rows[pending] = domain.Image{ID: pending, Status: domain.StatusPending}
	m.rows[indexed] = domain.Image{ID: indexed, Status: domain.StatusIndexed}
	admin := &service.Admin{Repo: m, Queue: m}

	n, err := admin.Reindex(context.Background(), service.ScopeUnindexed)
	if err != nil || n != 1 || m.jobs[0].id != pending || m.jobs[0].force {
		t.Fatalf("unindexed: n=%d %v jobs=%+v", n, err, m.jobs)
	}
	m.jobs = nil
	n, err = admin.Reindex(context.Background(), service.ScopeAll)
	if err != nil || n != 2 || !m.jobs[0].force || !m.jobs[1].force {
		t.Fatalf("all: n=%d %v jobs=%+v", n, err, m.jobs)
	}
	if _, err = admin.Reindex(context.Background(), "bogus"); domain.KindOf(err) != domain.KindInvalid {
		t.Fatalf("bad scope: %v", err)
	}
	m.enqueueErr = errors.New("rabbit down")
	if _, err = admin.Reindex(context.Background(), service.ScopeAll); domain.KindOf(err) != domain.KindUnavailable {
		t.Fatalf("queue down: %v", err)
	}
}

func TestRequeueStuckQueuesClaimedImagesAndReleasesWhatItCouldNot(t *testing.T) {
	t.Parallel()
	m := newMem()
	admin := &service.Admin{Repo: m, Queue: m}
	a, b := uuid.New(), uuid.New()

	m.stuck = []uuid.UUID{a, b}
	n, err := admin.RequeueStuck(context.Background())
	if err != nil || n != 2 || len(m.jobs) != 2 || m.jobs[0].id != a || m.jobs[1].force || len(m.released) != 0 {
		t.Fatalf("n=%d %v jobs=%+v released=%v", n, err, m.jobs, m.released)
	}

	m.stuck, m.enqueueErr = []uuid.UUID{a, b}, errors.New("rabbit down")
	n, err = admin.RequeueStuck(context.Background())
	if err == nil || n != 0 || len(m.released) != 2 {
		t.Fatalf("queue down: n=%d %v released=%v", n, err, m.released)
	}
}

func TestSearchCutsOffWeakHits(t *testing.T) {
	t.Parallel()
	ids := []uuid.UUID{uuid.New(), uuid.New(), uuid.New(), uuid.New()}
	scores := []float32{0.12, 0.11, 0.05, 0.02}
	build := func() *mem {
		m := newMem()
		for i, id := range ids {
			m.rows[id] = domain.Image{
				ID: id, S3Key: "images/" + id.String(), Filename: id.String() + ".jpg", Status: domain.StatusIndexed,
			}
			m.hits = append(m.hits, hit(id, scores[i]))
		}
		return m
	}
	for name, tc := range map[string]struct {
		cfg  config.Search
		want int
	}{
		"no cut-off shows everything":     {config.Search{}, 4},
		"minimum score only":              {config.Search{MinScore: 0.07}, 2},
		"relative to the best hit only":   {config.Search{RelativeScore: 0.5}, 2},
		"both (0.6 x 0.12 = 0.072)":       {config.Search{MinScore: 0.07, RelativeScore: 0.6}, 2},
		"stricter relative cut-off":       {config.Search{RelativeScore: 0.95}, 1},
		"best hit below the minimum":      {config.Search{MinScore: 0.2}, 0},
		"minimum can drop the whole tail": {config.Search{MinScore: 0.11}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res, err := searchService(build(), tc.cfg).Search(context.Background(), me(), "hund", 10)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Hits) != tc.want {
				t.Fatalf("got %d hits, want %d", len(res.Hits), tc.want)
			}
		})
	}
}

func TestSearchCachesQueryEmbeddings(t *testing.T) {
	t.Parallel()
	m := newMem()
	s := searchService(m, config.Search{CacheSize: 2})
	ctx := context.Background()
	for _, q := range []string{"a", "a", "b", "a", "c", "a"} {
		if _, err := s.Search(ctx, me(), q, 5); err != nil {
			t.Fatal(err)
		}
	}
	// a, b, c miss; the second and fourth "a" hit; "c" evicts "b"; the last "a" is still cached.
	if got := m.embedCalls.Load(); got != 3 {
		t.Fatalf("sidecar called %d times, want 3", got)
	}
	nocache := newMem()
	if _, err := searchService(nocache, config.Search{}).Search(ctx, me(), "a", 5); err != nil {
		t.Fatal(err)
	}
	if _, err := searchService(nocache, config.Search{}).Search(ctx, me(), "a", 5); err != nil {
		t.Fatal(err)
	}
	if got := nocache.embedCalls.Load(); got != 2 {
		t.Fatalf("without a cache every query reaches the sidecar, got %d calls", got)
	}
}

func TestSearchDoesNotCacheAFailedEmbedding(t *testing.T) {
	t.Parallel()
	m := newMem()
	m.embedErr = errors.New("sidecar down")
	s := searchService(m, config.Search{CacheSize: 4})
	for range 2 {
		if _, err := s.Search(context.Background(), me(), "x", 5); err == nil {
			t.Fatal("want an error")
		}
	}
	m.embedErr = nil
	if _, err := s.Search(context.Background(), me(), "x", 5); err != nil {
		t.Fatalf("after recovery the query must work: %v", err)
	}
	if got := m.embedCalls.Load(); got != 3 {
		t.Fatalf("calls = %d, want 3 (failures are not cached)", got)
	}
}

func TestSearchHidesImagesThatAreNotIndexed(t *testing.T) {
	t.Parallel()
	m := newMem()
	ok, failed, pending := uuid.New(), uuid.New(), uuid.New()
	for id, st := range map[uuid.UUID]domain.ImageStatus{
		ok: domain.StatusIndexed, failed: domain.StatusFailed, pending: domain.StatusPending,
	} {
		m.rows[id] = domain.Image{ID: id, S3Key: "images/" + id.String(), Filename: id.String() + ".jpg", Status: st}
	}
	// a failed re-index leaves the old vector in the store; the image must not be found through it
	m.hits = []domain.VectorHit{hit(failed, 0.9), hit(ok, 0.8), hit(pending, 0.7)}
	res, err := searchService(m, config.Search{}).Search(context.Background(), me(), "hund", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 || res.Hits[0].ID != ok {
		t.Fatalf("only the indexed image may be returned, got %+v", res.Hits)
	}
}

func TestRelativeCutoffDoesNotDropEverythingWhenTheBestScoreIsNegative(t *testing.T) {
	t.Parallel()
	m := newMem()
	for i, score := range []float32{-0.05, -0.2} {
		id := uuid.New()
		m.rows[id] = domain.Image{
			ID:       id,
			S3Key:    "images/" + id.String(),
			Filename: strconv.Itoa(i),
			Status:   domain.StatusIndexed,
		}
		m.hits = append(m.hits, hit(id, score))
	}
	// 0.6 x -0.05 is -0.03, which is above the best hit itself: a naive floor would reject every result
	res, err := searchService(m, config.Search{RelativeScore: 0.6}).Search(context.Background(), me(), "hund", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) == 0 {
		t.Fatal("the best hit must survive the relative cut-off")
	}
}

func TestUploadDoesNotLeaveAnObjectBehindWhenTheRecordCannotBeInserted(t *testing.T) {
	t.Parallel()
	m := newMem()
	m.insertErr = errors.New("postgres: connection reset")
	svc := imageService(m, 25<<20)
	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 64)...)
	_, err := svc.Upload(context.Background(), service.UploadInput{
		OwnerID: uuid.New(), Filename: "a.png", Size: int64(len(png)), Content: bytes.NewReader(png),
	})
	if err == nil {
		t.Fatal("the upload must fail when the record cannot be written")
	}
	if len(m.blobs) != 0 {
		t.Fatalf("%d object(s) stay in the bucket without a record", len(m.blobs))
	}
}
