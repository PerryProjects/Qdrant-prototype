package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/infra/postgres"
	"github.com/perryprojects/qdrant-prototype/internal/logging"
	gormpg "gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// Integration tests: need TEST_DATABASE_URL (e.g. postgres://app:app@127.0.0.1:5432/images). Every test gets
// its own throw-away schema, created from the same Atlas migration files that production applies.
func setup(t *testing.T) (*postgres.Store, *gorm.DB, context.Context) {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	admin, err := gorm.Open(gormpg.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	schema := "t_" + uuid.NewString()[:8]
	if err := admin.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(dsn)
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	raw, err := gorm.Open(gormpg.Open(u.String()), &gorm.Config{Logger: gormlogger.Discard}) // no prepared statements: files hold several statements
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob("../../../db/migrations/*.sql")
	if err != nil || len(files) == 0 {
		t.Fatalf("migration files not found: %v", err)
	}
	slices.Sort(files)
	for _, f := range files {
		sqlText, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := raw.Exec(string(sqlText)).Error; err != nil {
			t.Fatalf("applying %s: %v", f, err)
		}
	}
	st, err := postgres.Open(ctx, u.String(), postgres.Deps{Log: logging.Nop()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		st.Close()
		admin.Exec("DROP SCHEMA " + schema + " CASCADE")
	})
	return st, raw, ctx
}

func newImage(key string) domain.Image {
	return domain.Image{ID: uuid.New(), S3Key: key, Filename: key + ".jpg", ContentType: "image/jpeg", SizeBytes: 10}
}

func TestImageLifecycle(t *testing.T) {
	st, _, ctx := setup(t)
	repo := st.Images()
	a := newImage("images/a")
	if err := repo.Insert(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := repo.Insert(ctx, domain.Image{ID: uuid.New(), S3Key: "images/a"}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("duplicate s3_key must be a conflict, got %v", err)
	}
	got, err := repo.Get(ctx, a.ID)
	if err != nil || got.Status != domain.StatusPending || got.Filename != "images/a.jpg" || got.SizeBytes != 10 || got.IndexedAt != nil || got.OwnerID != nil {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, err := repo.Get(ctx, uuid.New()); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}

	if err := repo.MarkFailed(ctx, a.ID, "boom"); err != nil {
		t.Fatal(err)
	}
	if got, _ = repo.Get(ctx, a.ID); got.Status != domain.StatusFailed || got.Error != "boom" {
		t.Fatalf("after fail: %+v", got)
	}
	b := newImage("images/b")
	_ = repo.Insert(ctx, b)
	if err := repo.MarkIndexed(ctx, []uuid.UUID{a.ID, b.ID}, "m1"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []uuid.UUID{a.ID, b.ID} {
		if got, _ = repo.Get(ctx, id); got.Status != domain.StatusIndexed || got.Model != "m1" || got.Error != "" || got.IndexedAt == nil {
			t.Fatalf("after batch index: %+v", got)
		}
	}
	if err := repo.MarkIndexed(ctx, nil, "m1"); err != nil {
		t.Fatalf("empty batch must be a no-op: %v", err)
	}

	// UpsertByKey registers once and returns the existing row (incl. status) on repeat.
	c1, err := repo.UpsertByKey(ctx, domain.Image{ID: uuid.New(), S3Key: "photos/c.png", Filename: "c.png"})
	if err != nil || c1.Status != domain.StatusPending || c1.Filename != "c.png" {
		t.Fatalf("upsert new: %+v, %v", c1, err)
	}
	c2, err := repo.UpsertByKey(ctx, domain.Image{ID: uuid.New(), S3Key: "photos/c.png"})
	if err != nil || c2.ID != c1.ID {
		t.Fatalf("upsert existing must return the same row: %+v vs %+v, %v", c2, c1, err)
	}

	many, err := repo.GetMany(ctx, []uuid.UUID{a.ID, c1.ID, uuid.New()})
	if err != nil || len(many) != 2 {
		t.Fatalf("GetMany: %d rows, %v", len(many), err)
	}
	if m, err := repo.GetMany(ctx, nil); err != nil || len(m) != 0 {
		t.Fatalf("GetMany(nil): %v %v", m, err)
	}
	stats, err := repo.Stats(ctx)
	if err != nil || stats[domain.StatusIndexed] != 2 || stats[domain.StatusPending] != 1 || stats[domain.StatusFailed] != 0 {
		t.Fatalf("stats %v, %v", stats, err)
	}
}

func TestOwnerIsStored(t *testing.T) {
	st, _, ctx := setup(t)
	u, err := st.Users().Create(ctx, domain.User{ID: uuid.New(), Email: "o@example.com", PasswordHash: "x", Role: domain.RoleUser})
	if err != nil {
		t.Fatal(err)
	}
	img := newImage("images/owned")
	img.OwnerID = &u.ID
	if err := st.Images().Insert(ctx, img); err != nil {
		t.Fatal(err)
	}
	got, _ := st.Images().Get(ctx, img.ID)
	if got.OwnerID == nil || *got.OwnerID != u.ID {
		t.Fatalf("owner lost: %+v", got.OwnerID)
	}
}

func TestListKeysetPaginationHandlesTimestampTies(t *testing.T) {
	st, raw, ctx := setup(t)
	repo := st.Images()
	const n = 7
	for i := range n {
		if err := repo.Insert(ctx, newImage(fmt.Sprintf("k/%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	// Give 5 images the identical timestamp: only the (created_at, id) tuple keeps paging correct.
	if err := raw.Exec("UPDATE images SET created_at = '2026-01-01T00:00:00Z' WHERE s3_key IN ('k/0','k/1','k/2','k/3','k/4')").Error; err != nil {
		t.Fatal(err)
	}
	seen := map[uuid.UUID]bool{}
	var order []time.Time
	cursor, pages := "", 0
	for {
		items, next, err := repo.List(ctx, 3, cursor)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for _, im := range items {
			if seen[im.ID] {
				t.Fatalf("image %s returned twice", im.ID)
			}
			seen[im.ID] = true
			order = append(order, im.CreatedAt)
		}
		if next == "" {
			break
		}
		cursor = next
	}
	if len(seen) != n || pages != 3 {
		t.Fatalf("saw %d of %d images in %d pages", len(seen), n, pages)
	}
	for i := 1; i < len(order); i++ {
		if order[i].After(order[i-1]) {
			t.Fatalf("not newest first at %d: %v", i, order)
		}
	}
	if _, _, err := repo.List(ctx, 3, "not-a-cursor"); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("garbage cursor must be an invalid-input error, got %v", err)
	}
}

func TestIDsIteratorPagesAndStopsEarly(t *testing.T) {
	st, _, ctx := setup(t)
	repo := st.Images()
	var all []uuid.UUID
	for i := range 1100 { // more than two internal pages
		im := newImage(fmt.Sprintf("bulk/%d", i))
		all = append(all, im.ID)
		if err := repo.Insert(ctx, im); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.MarkIndexed(ctx, all[:100], "m"); err != nil {
		t.Fatal(err)
	}
	count := func(onlyUnindexed bool) int {
		n, prev := 0, uuid.Nil
		for id, err := range repo.IDs(ctx, onlyUnindexed) {
			if err != nil {
				t.Fatal(err)
			}
			if id.String() <= prev.String() {
				t.Fatalf("ids not strictly ascending: %s after %s", id, prev)
			}
			prev = id
			n++
		}
		return n
	}
	if n := count(false); n != 1100 {
		t.Fatalf("all: %d", n)
	}
	if n := count(true); n != 1000 {
		t.Fatalf("unindexed: %d", n)
	}
	n := 0
	for range repo.IDs(ctx, false) {
		if n++; n == 10 {
			break // early exit must not leak or panic
		}
	}
}

func TestUsers(t *testing.T) {
	st, _, ctx := setup(t)
	users := st.Users()
	u, err := users.Create(ctx, domain.User{ID: uuid.New(), Email: "a@example.com", PasswordHash: "h", Role: domain.RoleAdmin})
	if err != nil || u.CreatedAt.IsZero() || u.Role != domain.RoleAdmin {
		t.Fatalf("%+v, %v", u, err)
	}
	if _, err := users.Create(ctx, domain.User{ID: uuid.New(), Email: "a@example.com", PasswordHash: "h", Role: domain.RoleUser}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("duplicate e-mail must be a conflict, got %v", err)
	}
	if _, err := users.Create(ctx, domain.User{ID: uuid.New(), Email: "x@example.com", PasswordHash: "h", Role: "root"}); err == nil {
		t.Fatal("unknown role must be rejected by the database constraint")
	}
	got, err := users.GetByEmail(ctx, "  A@Example.COM ")
	if err != nil || got.ID != u.ID {
		t.Fatalf("lookup must normalize the e-mail: %+v, %v", got, err)
	}
	if _, err := users.GetByEmail(ctx, "nobody@example.com"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("want not found, got %v", err)
	}
	if n, err := users.Count(ctx); err != nil || n != 1 {
		t.Fatalf("count = %d, %v", n, err)
	}
}

func TestRefreshTokenRotationIsAtomic(t *testing.T) {
	st, _, ctx := setup(t)
	u, _ := st.Users().Create(ctx, domain.User{ID: uuid.New(), Email: "t@example.com", PasswordHash: "h", Role: domain.RoleUser})
	tokens := st.RefreshTokens()
	old := domain.RefreshToken{ID: uuid.New(), UserID: u.ID, Hash: "hash-old", ExpiresAt: time.Now().Add(time.Hour)}
	if err := tokens.Create(ctx, old); err != nil {
		t.Fatal(err)
	}
	got, err := tokens.GetByHash(ctx, "hash-old")
	if err != nil || got.RevokedAt != nil || got.UserID != u.ID {
		t.Fatalf("%+v, %v", got, err)
	}

	// Two concurrent rotations of the same token: exactly one may win.
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for i := range 2 {
		wg.Go(func() {
			results <- tokens.Rotate(ctx, old.ID, domain.RefreshToken{ID: uuid.New(), UserID: u.ID, Hash: fmt.Sprintf("hash-new-%d", i), ExpiresAt: time.Now().Add(time.Hour)})
		})
	}
	wg.Wait()
	close(results)
	var ok, conflict int
	for err := range results {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, domain.ErrConflict):
			conflict++
		default:
			t.Fatalf("unexpected error %v", err)
		}
	}
	if ok != 1 || conflict != 1 {
		t.Fatalf("rotation winners=%d conflicts=%d, want 1/1", ok, conflict)
	}
	if got, _ = tokens.GetByHash(ctx, "hash-old"); got.RevokedAt == nil || got.ReplacedBy == nil {
		t.Fatalf("old token must be revoked and linked to its successor: %+v", got)
	}

	if err := tokens.RevokeAllForUser(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"hash-new-0", "hash-new-1"} {
		if g, err := tokens.GetByHash(ctx, h); err == nil && g.RevokedAt == nil {
			t.Fatalf("token %s still live after RevokeAllForUser", h)
		}
	}
	expired := domain.RefreshToken{ID: uuid.New(), UserID: u.ID, Hash: "hash-expired", ExpiresAt: time.Now().Add(-time.Hour)}
	_ = tokens.Create(ctx, expired)
	if n, err := tokens.DeleteExpired(ctx, time.Now()); err != nil || n < 1 {
		t.Fatalf("deleted %d, %v", n, err)
	}
	if _, err := tokens.GetByHash(ctx, "hash-expired"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expired token must be gone: %v", err)
	}
}

func TestRateLimitCountsAtomicallyAcrossConnections(t *testing.T) {
	st, raw, ctx := setup(t)
	repo := st.RateLimits()

	// 40 concurrent hits (as from several replicas): every count 1..40 must be handed out exactly once.
	var wg sync.WaitGroup
	counts := make(chan int, 40)
	for range 40 {
		wg.Go(func() {
			n, err := repo.Hit(ctx, "login:203.0.113.5")
			if err != nil {
				t.Error(err)
			}
			counts <- n
		})
	}
	wg.Wait()
	close(counts)
	seen := map[int]bool{}
	for n := range counts {
		if seen[n] {
			t.Fatalf("count %d handed out twice: the counter is not atomic", n)
		}
		seen[n] = true
	}
	for i := 1; i <= 40; i++ {
		if !seen[i] {
			t.Fatalf("count %d missing", i)
		}
	}
	if n, _ := repo.Hit(ctx, "login:203.0.113.6"); n != 1 {
		t.Fatalf("another key starts at 1, got %d", n)
	}

	// stale windows are purged, the current one is kept
	if err := raw.Exec("INSERT INTO rate_limits (key, window_start, hits) VALUES ('old', now() - interval '3 hours', 9)").Error; err != nil {
		t.Fatal(err)
	}
	if n, err := repo.DeleteStale(ctx); err != nil || n != 1 {
		t.Fatalf("purged %d, %v; want exactly the stale row", n, err)
	}
	if n, _ := repo.Hit(ctx, "login:203.0.113.5"); n != 41 {
		t.Fatalf("the current window must survive the purge, got %d", n)
	}
}
