package service_test

import (
	"context"
	"errors"
	"math"
	"testing"

	"github.com/google/uuid"

	"github.com/perryprojects/qdrant-prototype/internal/config"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/service"
)

func indexed(m *mem, id uuid.UUID) {
	m.rows[id] = domain.Image{
		ID:       id,
		S3Key:    "images/" + id.String(),
		Filename: id.String() + ".jpg",
		Status:   domain.StatusIndexed,
	}
}

func near(a, b float32) bool { return math.Abs(float64(a-b)) < 1e-4 }

func TestRefineMovesTheQueryTowardsLikedAndAwayFromUnlikedImages(t *testing.T) {
	t.Parallel()
	m := newMem() // the query vector of the fake embedder is (1, 0)
	liked, unliked := uuid.New(), uuid.New()
	m.stored = map[string][]float32{
		liked.String():   {0, 5},
		unliked.String(): {3, 0},
	} // not unit length: they are normalised
	indexed(m, liked)
	indexed(m, unliked)

	res, err := searchService(m, config.Search{}).Refine(context.Background(), me(), "hund", 5, service.Refinement{
		Like: []uuid.UUID{liked}, Unlike: []uuid.UUID{unliked},
	})
	if err != nil || res.Query != "hund" {
		t.Fatalf("%+v %v", res, err)
	}
	// (1, 0) + 0.2*(0, 1) - 0.1*(1, 0)
	if len(m.lastQuery) != 2 || !near(m.lastQuery[0], 0.9) || !near(m.lastQuery[1], 0.2) {
		t.Fatalf("query vector %v", m.lastQuery)
	}
}

func TestRefineIgnoresImagesThatAreNotInTheIndex(t *testing.T) {
	t.Parallel()
	m := newMem()
	res, err := searchService(
		m,
		config.Search{},
	).Refine(context.Background(), me(), "hund", 5, service.Refinement{Like: []uuid.UUID{uuid.New()}})
	if err != nil || len(res.Hits) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if len(m.lastQuery) != 2 || m.lastQuery[0] != 1 || m.lastQuery[1] != 0 {
		t.Fatalf("an unknown image must leave the query alone, got %v", m.lastQuery)
	}
}

func TestRefinedSearchUsesOnlyTheRelativeCutoff(t *testing.T) {
	t.Parallel()
	a, b, liked := uuid.New(), uuid.New(), uuid.New()
	build := func() *mem {
		m := newMem()
		for _, id := range []uuid.UUID{a, b, liked} {
			indexed(m, id)
		}
		m.hits = []domain.VectorHit{hit(a, 0.05), hit(b, 0.045)} // below the minimum score of 0.07
		m.stored = map[string][]float32{liked.String(): {0, 1}}
		return m
	}
	opts := config.Search{MinScore: 0.07, RelativeScore: 0.5}
	plain, err := searchService(build(), opts).Search(context.Background(), me(), "hund", 5)
	if err != nil || len(plain.Hits) != 0 {
		t.Fatalf("a plain search applies the minimum score: %+v %v", plain, err)
	}
	refined, err := searchService(build(), opts).Refine(context.Background(), me(), "hund", 5,
		service.Refinement{Like: []uuid.UUID{liked}})
	if err != nil || len(refined.Hits) != 2 {
		t.Fatalf("a refined search must not apply it: %+v %v", refined, err)
	}
}

func TestRefineRejectsTooMuchFeedback(t *testing.T) {
	t.Parallel()
	var many []uuid.UUID
	for range service.MaxFeedback + 1 {
		many = append(many, uuid.New())
	}
	for name, ref := range map[string]service.Refinement{"like": {Like: many}, "unlike": {Unlike: many}} {
		_, err := searchService(newMem(), config.Search{}).Refine(context.Background(), me(), "hund", 5, ref)
		var de *domain.Error
		if !errors.As(err, &de) || de.Kind != domain.KindInvalid {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestSimilarRecommendsFromTheStoredVectorWithOnlyItsOwnMinimum(t *testing.T) {
	t.Parallel()
	m := newMem()
	self, other, far := uuid.New(), uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{self, other, far} {
		indexed(m, id)
	}
	m.hits = []domain.VectorHit{hit(other, 0.6), hit(far, 0.54)} // the search cut-offs would drop both

	res, err := searchService(
		m,
		config.Search{MinScore: 0.9, RelativeScore: 0.99, SimilarMinScore: 0.55},
	).Similar(context.Background(), me(), self, 7)
	if err != nil || len(res.Hits) != 1 || res.Hits[0].ID != other || res.Query != self.String() {
		t.Fatalf("%+v %v", res, err)
	}
	if len(m.recommended) != 1 || m.recommended[0] != self.String() || m.lastLimit != 7 ||
		m.lastScope != (domain.VectorScope{Model: "m1", Owner: me().String()}) {
		t.Fatalf("recommend called with %v limit=%d scope=%+v", m.recommended, m.lastLimit, m.lastScope)
	}
}

func TestSimilarNeedsAnIndexedImageAndAValidLimit(t *testing.T) {
	t.Parallel()
	m := newMem()
	pending := uuid.New()
	m.rows[pending] = domain.Image{ID: pending, Status: domain.StatusPending}
	s := searchService(m, config.Search{})
	for name, id := range map[string]uuid.UUID{"unknown": uuid.New(), "not indexed": pending} {
		_, err := s.Similar(context.Background(), me(), id, 5)
		var de *domain.Error
		if !errors.As(err, &de) || de.Kind != domain.KindNotFound {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(m.recommended) != 0 {
		t.Fatalf("the vector store must not be asked: %v", m.recommended)
	}
	for _, limit := range []int{0, service.MaxHits + 1} {
		_, err := s.Similar(context.Background(), me(), pending, limit)
		var de *domain.Error
		if !errors.As(err, &de) || de.Kind != domain.KindInvalid {
			t.Errorf("limit %d: %v", limit, err)
		}
	}
}

func TestOtherUsersImagesNeverShowUpOrSteerTheQuery(t *testing.T) {
	t.Parallel()
	m := newMem()
	mine, theirs := uuid.New(), uuid.New()
	indexed(m, mine)
	indexed(m, theirs)
	someoneElse := uuid.New()
	row := m.rows[theirs]
	row.OwnerID = &someoneElse
	m.rows[theirs] = row
	// The vector store answers with both, as a stale owner field would.
	m.hits = []domain.VectorHit{hit(theirs, 0.3), hit(mine, 0.2)}
	m.stored = map[string][]float32{theirs.String(): {0, 1}}
	s := searchService(m, config.Search{})

	res, err := s.Refine(context.Background(), me(), "hund", 5, service.Refinement{Like: []uuid.UUID{theirs}})
	if err != nil || len(res.Hits) != 1 || res.Hits[0].ID != mine {
		t.Fatalf("only my image may be returned: %+v %v", res, err)
	}
	if len(m.lastQuery) != 2 || m.lastQuery[0] != 1 || m.lastQuery[1] != 0 {
		t.Fatalf("another user's image must not move the query, got %v", m.lastQuery)
	}
	if _, err = s.Similar(context.Background(), me(), theirs, 5); domain.KindOf(err) != domain.KindNotFound {
		t.Fatalf("similar to another user's image: %v", err)
	}
	images := imageService(m, 25<<20)
	if _, err = images.Get(context.Background(), me(), theirs); domain.KindOf(err) != domain.KindNotFound {
		t.Fatalf("get another user's image: %v", err)
	}
	list, _, err := images.List(context.Background(), me(), 10, "")
	if err != nil || len(list) != 1 || list[0].ID != mine {
		t.Fatalf("list = %+v %v", list, err)
	}
}
