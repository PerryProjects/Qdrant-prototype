package db_test

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/perryprojects/qdrant-prototype/internal/db"
)

// Integration test: needs TEST_DATABASE_URL (e.g. postgres://app:app@127.0.0.1:5432/images).
// Each run uses its own throw-away schema.
func setup(t *testing.T) (*db.DB, context.Context) {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	schema := "t_" + uuid.NewString()[:8]
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
		admin.Close()
	})
	sep := "?"
	if containsQuery(url) {
		sep = "&"
	}
	d, err := db.Connect(ctx, url+sep+"search_path="+schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	return d, ctx
}

func containsQuery(u string) bool {
	for _, c := range u {
		if c == '?' {
			return true
		}
	}
	return false
}

func TestMigrateIsIdempotentAndConcurrencySafe(t *testing.T) {
	d, ctx := setup(t)
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- d.Migrate(ctx) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent migrate: %v", err)
		}
	}
	if err := d.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestImageLifecycle(t *testing.T) {
	d, ctx := setup(t)
	if err := d.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	a := db.Image{ID: uuid.New(), S3Key: "images/a", Filename: "a.jpg", ContentType: "image/jpeg", SizeBytes: 10}
	if err := d.Insert(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := d.Insert(ctx, db.Image{ID: uuid.New(), S3Key: "images/a"}); err == nil {
		t.Fatal("duplicate s3_key must be rejected")
	}
	got, err := d.Get(ctx, a.ID)
	if err != nil || got.Status != db.StatusPending || got.Filename != "a.jpg" || got.SizeBytes != 10 || got.IndexedAt != nil {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, err := d.Get(ctx, uuid.New()); err != db.ErrNotFound {
		t.Fatalf("want ErrNotFound, got %v", err)
	}

	if err := d.MarkFailed(ctx, a.ID, "boom"); err != nil {
		t.Fatal(err)
	}
	if got, _ = d.Get(ctx, a.ID); got.Status != db.StatusFailed || got.Error != "boom" {
		t.Fatalf("after fail: %+v", got)
	}
	if err := d.MarkIndexed(ctx, a.ID, "m1"); err != nil {
		t.Fatal(err)
	}
	if got, _ = d.Get(ctx, a.ID); got.Status != db.StatusIndexed || got.Model != "m1" || got.Error != "" || got.IndexedAt == nil {
		t.Fatalf("after index: %+v", got)
	}

	// UpsertByKey: registers once, returns the existing row (incl. its status) on repeat.
	b, err := d.UpsertByKey(ctx, db.Image{ID: uuid.New(), S3Key: "photos/b.png", Filename: "b.png"})
	if err != nil || b.Status != db.StatusPending {
		t.Fatalf("upsert new: %+v, %v", b, err)
	}
	b2, err := d.UpsertByKey(ctx, db.Image{ID: uuid.New(), S3Key: "photos/b.png"})
	if err != nil || b2.ID != b.ID {
		t.Fatalf("upsert existing must return the same row: %+v vs %+v, %v", b2, b, err)
	}

	many, err := d.GetMany(ctx, []uuid.UUID{a.ID, b.ID, uuid.New()})
	if err != nil || len(many) != 2 {
		t.Fatalf("GetMany: %d rows, %v", len(many), err)
	}
	if m, err := d.GetMany(ctx, nil); err != nil || len(m) != 0 {
		t.Fatalf("GetMany(nil): %v %v", m, err)
	}

	st, err := d.Stats(ctx)
	if err != nil || st[db.StatusIndexed] != 1 || st[db.StatusPending] != 1 || st[db.StatusFailed] != 0 {
		t.Fatalf("stats %v, %v", st, err)
	}
}

func TestListIDsPagingAndFilter(t *testing.T) {
	d, ctx := setup(t)
	if err := d.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var all []uuid.UUID
	for i := 0; i < 7; i++ {
		id := uuid.New()
		all = append(all, id)
		if err := d.Insert(ctx, db.Image{ID: id, S3Key: fmt.Sprintf("k/%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.MarkIndexed(ctx, all[0], "m"); err != nil {
		t.Fatal(err)
	}
	collect := func(only bool) map[uuid.UUID]bool {
		seen := map[uuid.UUID]bool{}
		var after uuid.UUID
		for {
			ids, err := d.ListIDs(ctx, only, after, 3)
			if err != nil {
				t.Fatal(err)
			}
			if len(ids) == 0 {
				return seen
			}
			for _, id := range ids {
				if seen[id] {
					t.Fatalf("id %s returned twice while paging", id)
				}
				seen[id] = true
			}
			after = ids[len(ids)-1]
		}
	}
	if n := len(collect(false)); n != 7 {
		t.Fatalf("all: %d, want 7", n)
	}
	un := collect(true)
	if len(un) != 6 || un[all[0]] {
		t.Fatalf("unindexed: %d entries, includes indexed=%v", len(un), un[all[0]])
	}
}
