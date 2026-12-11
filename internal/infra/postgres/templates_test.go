package postgres_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
)

func TestTemplatesUpsertKeepsTheScreenshotAndTheIndexingState(t *testing.T) {
	t.Parallel()
	st, _, ctx := setup(t)
	repo := st.Templates()
	published := time.Date(2024, 11, 29, 8, 0, 0, 0, time.UTC)
	a := domain.EmailTemplate{ID: uuid.New(), Subject: "Black Friday", Categories: []string{"Black Friday", "Sale"},
		Tags: []string{"fashion"}, PublishedAt: &published, SourceScreenshot: "https://example.com/a.png"}
	b := domain.EmailTemplate{ID: uuid.New(), Subject: "Welcome"} // no lists: stored as []
	if err := repo.Upsert(ctx, []domain.EmailTemplate{a, b}); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetScreenshotKey(ctx, a.ID, "templates/a.png"); err != nil {
		t.Fatal(err)
	}
	if err := repo.MarkIndexed(ctx, []uuid.UUID{a.ID}, "bge", "siglip"); err != nil {
		t.Fatal(err)
	}
	a.Subject = "Black Friday: 40% off" // the crawl changed
	if err := repo.Upsert(ctx, []domain.EmailTemplate{a}); err != nil {
		t.Fatal(err)
	}
	got, err := repo.Get(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Subject != "Black Friday: 40% off" || got.ScreenshotKey != "templates/a.png" ||
		got.Status != domain.StatusIndexed || got.TextModel != "bge" || got.ImageModel != "siglip" ||
		len(got.Categories) != 2 || got.Categories[1] != "Sale" || got.Tags[0] != "fashion" ||
		!got.PublishedAt.Equal(published) {
		t.Fatalf("%+v", got)
	}
	if other, _ := repo.Get(ctx, b.ID); other.Categories == nil || len(other.Categories) != 0 {
		t.Fatalf("empty lists come back empty, not nil: %+v", other.Categories)
	}
}

func TestTemplatesForIndexingFindsUnindexedAndScreenshotlessTemplates(t *testing.T) {
	t.Parallel()
	st, _, ctx := setup(t)
	repo := st.Templates()
	a := domain.EmailTemplate{ID: uuid.New(), Subject: "indexed"}
	b := domain.EmailTemplate{ID: uuid.New(), Subject: "pending"}
	if err := repo.Upsert(ctx, []domain.EmailTemplate{a, b}); err != nil {
		t.Fatal(err)
	}
	if err := repo.MarkIndexed(ctx, []uuid.UUID{a.ID}, "bge", "siglip"); err != nil {
		t.Fatal(err)
	}
	pending, err := repo.ForIndexing(ctx, uuid.Nil, 10, false)
	if err != nil || len(pending) != 1 || pending[0].ID != b.ID {
		t.Fatalf("only the unindexed template: %+v %v", pending, err)
	}
	// Indexed, but its screenshot could not be copied: the next run tries again.
	noShot := domain.EmailTemplate{ID: uuid.New(), SourceScreenshot: "https://example.com/c.gif"}
	if err = repo.Upsert(ctx, []domain.EmailTemplate{noShot}); err != nil {
		t.Fatal(err)
	}
	if err = repo.MarkIndexed(ctx, []uuid.UUID{noShot.ID}, "bge", "siglip"); err != nil {
		t.Fatal(err)
	}
	if again, _ := repo.ForIndexing(ctx, uuid.Nil, 10, false); len(again) != 2 {
		t.Fatalf("the template without a screenshot copy must come again: %+v", again)
	}
	if err = repo.SetScreenshotKey(ctx, noShot.ID, "templates/c.gif"); err != nil {
		t.Fatal(err)
	}
	all, err := repo.ForIndexing(ctx, uuid.Nil, 10, true)
	if err != nil || len(all) != 3 {
		t.Fatalf("all: %+v %v", all, err)
	}
	if rest, _ := repo.ForIndexing(ctx, all[0].ID, 10, true); len(rest) != 2 || rest[0].ID != all[1].ID {
		t.Fatalf("keyset after the first: %+v", rest)
	}
	if err = repo.MarkFailed(ctx, b.ID, "refused\x00"); err != nil {
		t.Fatal(err)
	}
	many, err := repo.GetMany(ctx, []uuid.UUID{a.ID, b.ID, uuid.New()})
	if err != nil || len(many) != 2 || many[b.ID].Status != domain.StatusFailed || many[b.ID].Error != "refused" {
		t.Fatalf("%+v %v", many, err)
	}
	if _, err = repo.Get(ctx, uuid.New()); domain.KindOf(err) != domain.KindNotFound {
		t.Fatalf("unknown id: %v", err)
	}
}

func TestTemplateAnalysisIsReplacedAndListed(t *testing.T) {
	t.Parallel()
	st, _, ctx := setup(t)
	repo := st.Templates()
	day := func(d int) *time.Time { v := time.Date(2024, 1, d, 0, 0, 0, 0, time.UTC); return &v }
	ts := make([]domain.EmailTemplate, 5)
	ids := make([]uuid.UUID, len(ts))
	for i := range ts {
		ids[i] = uuid.New()
		ts[i] = domain.EmailTemplate{ID: ids[i], Subject: "t", Categories: []string{"Sale"}, PublishedAt: day(5 - i)}
	}
	if err := repo.Upsert(ctx, ts); err != nil {
		t.Fatal(err)
	}
	if err := repo.MarkIndexed(ctx, ids[:4], "bge", "siglip"); err != nil {
		t.Fatal(err)
	}
	if got, err := repo.ForAnalysis(ctx); err != nil || len(got) != 4 || got[0].Categories[0] != "Sale" {
		t.Fatalf("only indexed templates are analysed: %+v %v", got, err)
	}
	// A first analysis, then a second one that must replace it completely.
	err := repo.SaveAnalysis(ctx, []domain.TemplateGroup{{ID: 1, Label: "old", Size: 4}},
		[]domain.TemplateAnalysis{{ID: ids[4], GroupID: 1, DuplicateGroup: ids[4], DuplicateScore: 1}})
	if err != nil {
		t.Fatal(err)
	}
	err = repo.SaveAnalysis(ctx,
		[]domain.TemplateGroup{{ID: 1, Label: "Sale", Size: 3}, {ID: 2, Label: "News", Size: 1}},
		[]domain.TemplateAnalysis{
			{ID: ids[0], GroupID: 1, GroupScore: 0.5, DuplicateGroup: ids[1], DuplicateScore: 0.97},
			{ID: ids[1], GroupID: 1, GroupScore: 0.9, DuplicateGroup: ids[1], DuplicateScore: 0.97},
			{ID: ids[2], GroupID: 1, GroupScore: 0.7},
			{ID: ids[3], GroupID: 2, GroupScore: 0.8},
		})
	if err != nil {
		t.Fatal(err)
	}
	groups, err := repo.Groups(ctx)
	if err != nil || len(groups) != 2 || groups[0].Label != "Sale" || groups[1].Size != 1 {
		t.Fatalf("%+v %v", groups, err)
	}
	members, total, err := repo.GroupMembers(ctx, 1, 2, 0)
	if err != nil || total != 3 || len(members) != 2 || members[0].ID != ids[1] || members[1].ID != ids[2] {
		t.Fatalf("most typical first: %+v %d %v", members, total, err)
	}
	dups, total, err := repo.Duplicates(ctx, 10, 0)
	if err != nil || total != 1 || len(dups) != 1 || len(dups[0]) != 2 || dups[0][0].ID != ids[1] ||
		dups[0][0].DuplicateScore != 0.97 {
		t.Fatalf("oldest first: %+v %d %v", dups, total, err)
	}
	if old, _ := repo.Get(ctx, ids[4]); old.GroupID != 0 || old.DuplicateGroup != uuid.Nil {
		t.Fatalf("the first analysis must be gone: %+v", old)
	}
	if dups, total, err = repo.Duplicates(ctx, 10, 1); err != nil || total != 1 || len(dups) != 0 {
		t.Fatalf("past the end: %+v %d %v", dups, total, err)
	}
}
