package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	gormpg "gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"github.com/perryprojects/qdrant-prototype/internal/config"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/infra/postgres"
	"github.com/perryprojects/qdrant-prototype/internal/logging"
)

// Integration tests: need TEST_DATABASE_URL (e.g. postgres://app:app@127.0.0.1:5432/images). Every test gets
// its own throw-away schema, created from the same Atlas migration files that production applies, so the
// tests do not interfere and run in parallel.
func setup(t *testing.T) (*postgres.Store, *gorm.DB, context.Context) {
	t.Helper()
	return setupWithLog(t, logging.Nop())
}

func setupWithLog(t *testing.T, log *zap.SugaredLogger) (*postgres.Store, *gorm.DB, context.Context) {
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
	if err = admin.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	raw, err := gorm.Open(gormpg.Open(u.String()), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	applyMigrations(t, raw)
	pgCfg := config.Default().Postgres
	pgCfg.URL = u.String()
	st, err := postgres.Open(ctx, pgCfg, postgres.Deps{Log: log})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		st.Close()
		admin.Exec("DROP SCHEMA " + schema + " CASCADE")
	})
	return st, raw, ctx
}

// applyMigrations runs the migration files in order. Each file holds several statements, so the
// connection must not use prepared statements.
func applyMigrations(t *testing.T, db *gorm.DB) {
	t.Helper()
	files, err := filepath.Glob("../../../db/migrations/*.sql")
	if err != nil || len(files) == 0 {
		t.Fatalf("migration files not found: %v", err)
	}
	slices.Sort(files)
	for _, f := range files {
		sqlText, rerr := os.ReadFile(f)
		if rerr != nil {
			t.Fatal(rerr)
		}
		if xerr := db.Exec(string(sqlText)).Error; xerr != nil {
			t.Fatalf("applying %s: %v", f, xerr)
		}
	}
}

func newImage(key string) domain.Image {
	return domain.Image{ID: uuid.New(), S3Key: key, Filename: key + ".jpg", ContentType: "image/jpeg", SizeBytes: 10}
}

// newUser creates a user with the given role and returns its ID.
func newUser(t *testing.T, st *postgres.Store, role domain.Role) uuid.UUID {
	t.Helper()
	u, err := st.Users().Create(context.Background(), domain.User{
		ID: uuid.New(), Email: uuid.NewString() + "@example.com", PasswordHash: "h", Role: role,
	})
	if err != nil {
		t.Fatal(err)
	}
	return u.ID
}

func insertImage(t *testing.T, repo *postgres.ImageRepo, key string) domain.Image {
	t.Helper()
	im := newImage(key)
	if err := repo.Insert(context.Background(), im); err != nil {
		t.Fatal(err)
	}
	return im
}

func TestInsertAndGet(t *testing.T) {
	t.Parallel()
	st, _, ctx := setup(t)
	repo := st.Images()
	a := insertImage(t, repo, "images/a")
	if err := repo.Insert(ctx, domain.Image{ID: uuid.New(), S3Key: "images/a"}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("duplicate s3_key must be a conflict, got %v", err)
	}
	got, err := repo.Get(ctx, a.ID)
	if err != nil || got.Status != domain.StatusPending || got.Filename != "images/a.jpg" || got.SizeBytes != 10 ||
		got.IndexedAt != nil || got.OwnerID != nil {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, err = repo.Get(ctx, uuid.New()); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestMarkFailedAndIndexed(t *testing.T) {
	t.Parallel()
	st, _, ctx := setup(t)
	repo := st.Images()
	a, b := insertImage(t, repo, "images/a"), insertImage(t, repo, "images/b")
	if err := repo.MarkFailed(ctx, a.ID, "boom"); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.Get(ctx, a.ID); got.Status != domain.StatusFailed || got.Error != "boom" {
		t.Fatalf("after fail: %+v", got)
	}
	if err := repo.MarkIndexed(ctx, []uuid.UUID{a.ID, b.ID}, "m1"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []uuid.UUID{a.ID, b.ID} {
		got, _ := repo.Get(ctx, id)
		if got.Status != domain.StatusIndexed || got.Model != "m1" || got.Error != "" || got.IndexedAt == nil {
			t.Fatalf("after batch index: %+v", got)
		}
	}
	if err := repo.MarkIndexed(ctx, nil, "m1"); err != nil {
		t.Fatalf("empty batch must be a no-op: %v", err)
	}
}

func TestUpsertByKeyRegistersOnce(t *testing.T) {
	t.Parallel()
	st, _, ctx := setup(t)
	repo := st.Images()
	c1, err := repo.UpsertByKey(ctx, domain.Image{ID: uuid.New(), S3Key: "photos/c.png", Filename: "c.png"})
	if err != nil || c1.Status != domain.StatusPending || c1.Filename != "c.png" {
		t.Fatalf("upsert new: %+v, %v", c1, err)
	}
	c2, err := repo.UpsertByKey(ctx, domain.Image{ID: uuid.New(), S3Key: "photos/c.png"})
	if err != nil || c2.ID != c1.ID {
		t.Fatalf("upsert existing must return the same row: %+v vs %+v, %v", c2, c1, err)
	}
}

func TestGetManyAndStats(t *testing.T) {
	t.Parallel()
	st, _, ctx := setup(t)
	repo := st.Images()
	a, b, c := insertImage(t, repo, "images/a"), insertImage(t, repo, "images/b"), insertImage(t, repo, "images/c")
	if err := repo.MarkFailed(ctx, a.ID, "boom"); err != nil {
		t.Fatal(err)
	}
	if err := repo.MarkIndexed(ctx, []uuid.UUID{b.ID, c.ID}, "m1"); err != nil {
		t.Fatal(err)
	}
	many, err := repo.GetMany(ctx, []uuid.UUID{a.ID, c.ID, uuid.New()})
	if err != nil || len(many) != 2 {
		t.Fatalf("GetMany: %d rows, %v", len(many), err)
	}
	if m, merr := repo.GetMany(ctx, nil); merr != nil || len(m) != 0 {
		t.Fatalf("GetMany(nil): %v %v", m, merr)
	}
	stats, err := repo.Stats(ctx)
	if err != nil || stats[domain.StatusIndexed] != 2 || stats[domain.StatusFailed] != 1 ||
		stats[domain.StatusPending] != 0 {
		t.Fatalf("stats %v, %v", stats, err)
	}
}

func TestOwnerIsStored(t *testing.T) {
	t.Parallel()
	st, _, ctx := setup(t)
	u, err := st.Users().
		Create(ctx, domain.User{ID: uuid.New(), Email: "o@example.com", PasswordHash: "x", Role: domain.RoleUser})
	if err != nil {
		t.Fatal(err)
	}
	img := newImage("images/owned")
	img.OwnerID = &u.ID
	if err = st.Images().Insert(ctx, img); err != nil {
		t.Fatal(err)
	}
	got, _ := st.Images().Get(ctx, img.ID)
	if got.OwnerID == nil || *got.OwnerID != u.ID {
		t.Fatalf("owner lost: %+v", got.OwnerID)
	}
}

func TestListKeysetPaginationHandlesTimestampTies(t *testing.T) {
	t.Parallel()
	st, raw, ctx := setup(t)
	repo := st.Images()
	owner, other := newUser(t, st, domain.RoleUser), newUser(t, st, domain.RoleUser)
	const n = 7
	for i := range n {
		im := newImage(fmt.Sprintf("k/%d", i))
		im.OwnerID = &owner
		if err := repo.Insert(ctx, im); err != nil {
			t.Fatal(err)
		}
	}
	// Images of another user and without an owner never show up in the owner's list.
	foreign, unowned := newImage("k/foreign"), newImage("k/unowned")
	foreign.OwnerID = &other
	for _, im := range []domain.Image{foreign, unowned} {
		if err := repo.Insert(ctx, im); err != nil {
			t.Fatal(err)
		}
	}
	// Give 5 images the identical timestamp: only the (created_at, id) tuple keeps paging correct.
	if err := raw.Exec(
		"UPDATE images SET created_at = '2026-01-01T00:00:00Z' WHERE s3_key IN ('k/0','k/1','k/2','k/3','k/4')",
	).Error; err != nil {
		t.Fatal(err)
	}
	order, pages := listAll(t, repo, owner, 3)
	if len(order) != n || pages != 3 {
		t.Fatalf("saw %d of %d images in %d pages", len(order), n, pages)
	}
	for i := 1; i < len(order); i++ {
		if order[i].After(order[i-1]) {
			t.Fatalf("not newest first at %d: %v", i, order)
		}
	}
	if _, _, err := repo.List(ctx, owner, 3, "not-a-cursor"); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("garbage cursor must be an invalid-input error, got %v", err)
	}
}

// listAll pages through all images and returns their creation times in the order received. It fails the
// test when an image is returned twice.
func listAll(t *testing.T, repo *postgres.ImageRepo, owner uuid.UUID, pageSize int) ([]time.Time, int) {
	t.Helper()
	seen := map[uuid.UUID]bool{}
	var order []time.Time
	cursor, pages := "", 0
	for {
		items, next, err := repo.List(context.Background(), owner, pageSize, cursor)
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
			return order, pages
		}
		cursor = next
	}
}

func TestIDsIteratorPagesAndStopsEarly(t *testing.T) {
	t.Parallel()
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
	if n := countIDs(t, repo, false); n != 1100 {
		t.Fatalf("all: %d", n)
	}
	if n := countIDs(t, repo, true); n != 1000 {
		t.Fatalf("unindexed: %d", n)
	}
	n := 0
	for range repo.IDs(ctx, false) {
		if n++; n == 10 {
			break // early exit must not leak or panic
		}
	}
}

// countIDs iterates all IDs and checks that they come in strictly ascending order.
func countIDs(t *testing.T, repo *postgres.ImageRepo, onlyUnindexed bool) int {
	t.Helper()
	n, prev := 0, uuid.Nil
	for id, err := range repo.IDs(context.Background(), onlyUnindexed) {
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

func TestUsers(t *testing.T) {
	t.Parallel()
	st, _, ctx := setup(t)
	users := st.Users()
	u, err := users.Create(
		ctx,
		domain.User{ID: uuid.New(), Email: "a@example.com", PasswordHash: "h", Role: domain.RoleAdmin},
	)
	if err != nil || u.CreatedAt.IsZero() || u.Role != domain.RoleAdmin {
		t.Fatalf("%+v, %v", u, err)
	}
	if _, err = users.Create(
		ctx,
		domain.User{ID: uuid.New(), Email: "a@example.com", PasswordHash: "h", Role: domain.RoleUser},
	); !errors.Is(
		err,
		domain.ErrConflict,
	) {
		t.Fatalf("duplicate e-mail must be a conflict, got %v", err)
	}
	if _, err = users.Create(
		ctx,
		domain.User{ID: uuid.New(), Email: "x@example.com", PasswordHash: "h", Role: "root"},
	); err == nil {
		t.Fatal("unknown role must be rejected by the database constraint")
	}
	if n, cerr := users.Count(ctx); cerr != nil || n != 1 {
		t.Fatalf("count = %d, %v", n, cerr)
	}
}

func TestUserLookupNormalizesTheEmail(t *testing.T) {
	t.Parallel()
	st, _, ctx := setup(t)
	users := st.Users()
	u, err := users.Create(
		ctx,
		domain.User{ID: uuid.New(), Email: "a@example.com", PasswordHash: "h", Role: domain.RoleUser},
	)
	if err != nil {
		t.Fatal(err)
	}
	got, err := users.GetByEmail(ctx, "  A@Example.COM ")
	if err != nil || got.ID != u.ID {
		t.Fatalf("lookup must normalize the e-mail: %+v, %v", got, err)
	}
	if _, err = users.GetByEmail(ctx, "nobody@example.com"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("want not found, got %v", err)
	}
}

func TestRefreshTokenRotationIsAtomic(t *testing.T) {
	t.Parallel()
	st, _, ctx := setup(t)
	u, _ := st.Users().
		Create(ctx, domain.User{ID: uuid.New(), Email: "t@example.com", PasswordHash: "h", Role: domain.RoleUser})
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
}

func TestRevokeAllAndDeleteExpired(t *testing.T) {
	t.Parallel()
	st, _, ctx := setup(t)
	u, err := st.Users().
		Create(ctx, domain.User{ID: uuid.New(), Email: "t@example.com", PasswordHash: "h", Role: domain.RoleUser})
	if err != nil {
		t.Fatal(err)
	}
	tokens := st.RefreshTokens()
	for _, h := range []string{"hash-a", "hash-b"} {
		live := domain.RefreshToken{ID: uuid.New(), UserID: u.ID, Hash: h, ExpiresAt: time.Now().Add(time.Hour)}
		if err = tokens.Create(ctx, live); err != nil {
			t.Fatal(err)
		}
	}
	if err = tokens.RevokeAllForUser(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"hash-a", "hash-b"} {
		if g, gerr := tokens.GetByHash(ctx, h); gerr != nil || g.RevokedAt == nil {
			t.Fatalf("token %s still live after RevokeAllForUser: %+v, %v", h, g, gerr)
		}
	}
	expired := domain.RefreshToken{
		ID:        uuid.New(),
		UserID:    u.ID,
		Hash:      "hash-expired",
		ExpiresAt: time.Now().Add(-time.Hour),
	}
	_ = tokens.Create(ctx, expired)
	if n, verr := tokens.DeleteExpired(ctx, time.Now()); verr != nil || n < 1 {
		t.Fatalf("deleted %d, %v", n, verr)
	}
	if _, err = tokens.GetByHash(ctx, "hash-expired"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expired token must be gone: %v", err)
	}
}

func TestRateLimitCountsAtomicallyAcrossConnections(t *testing.T) {
	t.Parallel()
	st, _, ctx := setup(t)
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
}

func TestRateLimitPurgesStaleWindowsOnly(t *testing.T) {
	t.Parallel()
	st, raw, ctx := setup(t)
	repo := st.RateLimits()
	if n, _ := repo.Hit(ctx, "login:203.0.113.5"); n != 1 {
		t.Fatalf("first hit = %d", n)
	}
	if err := raw.Exec(
		"INSERT INTO rate_limits (key, window_start, hits) VALUES ('old', now() - interval '3 hours', 9)",
	).Error; err != nil {
		t.Fatal(err)
	}
	if n, err := repo.DeleteStale(ctx); err != nil || n != 1 {
		t.Fatalf("purged %d, %v; want exactly the stale row", n, err)
	}
	if n, _ := repo.Hit(ctx, "login:203.0.113.5"); n != 2 {
		t.Fatalf("the current window must survive the purge, got %d", n)
	}
}

func TestQueryLogsNeverContainBoundValues(t *testing.T) {
	t.Parallel()
	core, logs := observer.New(zapcore.DebugLevel)
	st, _, ctx := setupWithLog(t, zap.New(core).Sugar())
	users := st.Users()
	const secretHash = "SECRET-PASSWORD-HASH"
	mk := func(role domain.Role) domain.User {
		return domain.User{ID: uuid.New(), Email: "leak@example.com", PasswordHash: secretHash, Role: role}
	}
	if _, err := users.Create(ctx, mk(domain.RoleUser)); err != nil {
		t.Fatal(err)
	}
	// A duplicate is expected control flow: reported as a conflict, not logged as a failed query.
	if _, err := users.Create(ctx, mk(domain.RoleUser)); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("want a conflict, got %v", err)
	}
	if n := logs.Len(); n != 0 {
		t.Fatalf("a duplicate must not be logged, got %d entries: %v", n, logs.All())
	}
	// A real failure (role violates the check constraint) is logged, but without the bound values.
	if _, err := users.Create(ctx, mk("root")); err == nil {
		t.Fatal("unknown role must be rejected")
	}
	entries := logs.FilterMessage("query failed").All()
	if len(entries) != 1 {
		t.Fatalf("want one failed-query entry, got %v", logs.All())
	}
	for _, f := range entries[0].Context {
		leaked := strings.Contains(f.String, secretHash) || strings.Contains(f.String, "leak@example.com")
		if f.Key == "sql" && leaked {
			t.Fatalf("bound values leaked into the log: %s", f.String)
		}
	}
}

func TestOutagesAreRecognisedByTheirSQLState(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"server shutting down":     {&pgconn.PgError{Code: "57P01"}, true},
		"cannot connect now":       {&pgconn.PgError{Code: "57P03"}, true},
		"connection failure":       {&pgconn.PgError{Code: "08006"}, true},
		"too many connections":     {&pgconn.PgError{Code: "53300"}, true},
		"refused connection":       {&net.OpError{Op: "dial", Err: errors.New("connection refused")}, true},
		"unique violation":         {&pgconn.PgError{Code: "23505"}, false},
		"missing table":            {&pgconn.PgError{Code: "42P01"}, false},
		"invalid text (bad bytes)": {&pgconn.PgError{Code: "22021"}, false},
		"an ordinary error":        {errors.New("boom"), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := postgres.Unavailable(tc.err); got != tc.want {
				t.Fatalf("Unavailable(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestMarkFailedStoresAnyMessage(t *testing.T) {
	t.Parallel()
	st, _, ctx := setup(t)
	repo := st.Images()
	n := 0
	for name, msg := range map[string]string{
		// 1000 bytes would end in the middle of a two-byte character
		"long text that is cut inside a character":  strings.Repeat("a", 999) + "é" + strings.Repeat("é", 50),
		"NUL byte (PostgreSQL text cannot hold it)": "before\x00after",
		"invalid UTF-8": "caf\xe9 broken",
		"plain":         "boom",
	} {
		n++
		im := insertImage(t, repo, fmt.Sprintf("images/failed-%d", n))
		if err := repo.MarkFailed(ctx, im.ID, msg); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, err := repo.Get(ctx, im.ID)
		if err != nil || got.Status != domain.StatusFailed || !utf8.ValidString(got.Error) || len(got.Error) > 1000 {
			t.Fatalf("%s: stored %q (%d bytes), %v", name, got.Error[:min(len(got.Error), 40)], len(got.Error), err)
		}
	}
}

func TestClaimStuckTakesPendingImagesOnceUntilReleased(t *testing.T) {
	t.Parallel()
	st, _, ctx := setup(t)
	repo := st.Images()
	a, b, done := insertImage(t, repo, "images/a"), insertImage(t, repo, "images/b"), insertImage(t, repo, "images/c")
	if err := repo.MarkIndexed(ctx, []uuid.UUID{done.ID}, "m"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	claim := func(createdBefore time.Time) []uuid.UUID {
		t.Helper()
		ids, err := repo.ClaimStuck(ctx, createdBefore, now.Add(-time.Hour), 10)
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}
	if ids := claim(now.Add(-time.Hour)); len(ids) != 0 {
		t.Fatalf("images created after the cut-off were claimed: %v", ids)
	}
	if ids := claim(now.Add(time.Hour)); len(ids) != 2 || !slices.Contains(ids, a.ID) || !slices.Contains(ids, b.ID) {
		t.Fatalf("first claim = %v; want the two pending images", ids)
	}
	if ids := claim(now.Add(time.Hour)); len(ids) != 0 {
		t.Fatalf("second claim = %v; claimed images must wait", ids)
	}
	if err := repo.ReleaseClaim(ctx, []uuid.UUID{a.ID}); err != nil {
		t.Fatal(err)
	}
	if ids := claim(now.Add(time.Hour)); len(ids) != 1 || ids[0] != a.ID {
		t.Fatalf("after release = %v; want %v", ids, a.ID)
	}
}

func TestFirstAdminIsTheOldestAdministrator(t *testing.T) {
	t.Parallel()
	st, raw, ctx := setup(t)
	if _, err := st.Users().FirstAdmin(ctx); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("no admin yet: %v", err)
	}
	newUser(t, st, domain.RoleUser)
	second, first := newUser(t, st, domain.RoleAdmin), newUser(t, st, domain.RoleAdmin)
	if err := raw.Exec("UPDATE users SET created_at = now() - interval '1 day' WHERE id = ?", first).Error; err != nil {
		t.Fatal(err)
	}
	if u, err := st.Users().FirstAdmin(ctx); err != nil || u.ID != first || u.ID == second {
		t.Fatalf("first admin = %+v, %v; want %v", u, err, first)
	}
}
