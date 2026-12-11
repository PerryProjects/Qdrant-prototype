package service_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/perryprojects/qdrant-prototype/internal/config"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/logging"
	"github.com/perryprojects/qdrant-prototype/internal/service"
)

// boardMem is an in-memory board store.
type boardMem struct {
	mu     sync.Mutex
	boards map[uuid.UUID]domain.Board
}

func (b *boardMem) Favorites(ctx context.Context, owner uuid.UUID, name string) (domain.Board, error) {
	b.mu.Lock()
	for _, x := range b.boards {
		if x.OwnerID == owner && x.Favorites {
			b.mu.Unlock()
			return x, nil
		}
	}
	b.mu.Unlock()
	f, err := b.Create(ctx, owner, name)
	f.Favorites = true
	b.mu.Lock()
	b.boards[f.ID] = f
	b.mu.Unlock()
	return f, err
}

func (b *boardMem) List(_ context.Context, owner uuid.UUID) ([]domain.Board, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []domain.Board
	for _, x := range b.boards {
		if x.OwnerID == owner {
			out = append(out, x)
		}
	}
	return out, nil
}

func (b *boardMem) Create(_ context.Context, owner uuid.UUID, name string) (domain.Board, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	x := domain.Board{ID: uuid.New(), OwnerID: owner, Name: name}
	b.boards[x.ID] = x
	return x, nil
}

func (b *boardMem) Get(_ context.Context, id uuid.UUID) (domain.Board, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if x, ok := b.boards[id]; ok {
		x.Items = slices.Clone(x.Items)
		return x, nil
	}
	return domain.Board{}, domain.NewError(domain.KindNotFound, "not_found", "board not found")
}

func (b *boardMem) Update(_ context.Context, id uuid.UUID, name *string, shared *bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	x := b.boards[id]
	if name != nil {
		x.Name = *name
	}
	if shared != nil {
		x.Shared = *shared
	}
	b.boards[id] = x
	return nil
}

func (b *boardMem) Delete(_ context.Context, id uuid.UUID) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.boards, id)
	return nil
}

func (b *boardMem) AddItem(_ context.Context, id uuid.UUID, kind domain.ItemKind, item uuid.UUID) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	x := b.boards[id]
	x.Items = append([]domain.BoardItem{{Kind: kind, ID: item}}, x.Items...)
	b.boards[id] = x
	return nil
}

func (b *boardMem) RemoveItem(_ context.Context, id uuid.UUID, kind domain.ItemKind, item uuid.UUID) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	x := b.boards[id]
	x.Items = slices.DeleteFunc(x.Items, func(it domain.BoardItem) bool { return it.Kind == kind && it.ID == item })
	b.boards[id] = x
	return nil
}

func boardsService(m *mem, f *tpl) *service.Boards {
	return &service.Boards{
		Store: &boardMem{boards: map[uuid.UUID]domain.Board{}}, Templates: templateService(f),
		Images: searchService(m, config.Search{SimilarMinScore: 0.5}), Log: logging.Nop(),
	}
}

func TestBoardsBelongToTheirOwnerUnlessShared(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, f := newMem(), newTpl()
	s := boardsService(m, f)
	colleague := uuid.New()
	tplID, myImage, theirImage := uuid.New(), uuid.New(), uuid.New()
	f.rows[tplID] = domain.EmailTemplate{ID: tplID, Subject: "Sale"}
	m.rows[myImage] = own(domain.Image{ID: myImage, S3Key: "a.jpg", Status: domain.StatusIndexed})
	m.rows[theirImage] = domain.Image{ID: theirImage, OwnerID: &colleague, Status: domain.StatusIndexed}

	boards, err := s.List(ctx, me())
	if err != nil || len(boards) != 1 || !boards[0].Favorites {
		t.Fatalf("the favourites are created on first use: %+v %v", boards, err)
	}
	fav := boards[0].ID
	if err = s.AddItem(ctx, me(), fav, domain.ItemTemplate, tplID); err != nil {
		t.Fatal(err)
	}
	if err = s.AddItem(ctx, me(), fav, domain.ItemImage, myImage); err != nil {
		t.Fatal(err)
	}
	if err = s.AddItem(ctx, me(), fav, domain.ItemImage, theirImage); domain.KindOf(err) != domain.KindNotFound {
		t.Fatalf("someone else's image cannot be added: %v", err)
	}
	if err = s.Delete(ctx, me(), fav); domain.KindOf(err) != domain.KindInvalid {
		t.Fatalf("the favourites stay: %v", err)
	}

	if _, err = s.Get(ctx, colleague, fav); domain.KindOf(err) != domain.KindNotFound {
		t.Fatalf("a private board is hidden from others: %v", err)
	}
	shared := true
	if _, err = s.Update(ctx, me(), fav, nil, &shared); err != nil {
		t.Fatal(err)
	}
	v, err := s.Get(ctx, colleague, fav)
	if err != nil || v.Mine || len(v.Templates) != 1 || len(v.Images) != 1 || v.Images[0].ID != myImage {
		t.Fatalf("a shared board shows its items to others: %+v %v", v, err)
	}
	if err = s.AddItem(ctx, colleague, fav, domain.ItemTemplate, tplID); domain.KindOf(err) != domain.KindForbidden {
		t.Fatalf("only the owner changes a board: %v", err)
	}
	name := "Neu"
	if _, err = s.Update(ctx, me(), fav, &name, nil); domain.KindOf(err) != domain.KindInvalid {
		t.Fatalf("the favourites keep their name: %v", err)
	}
}

func TestBoardSuggestionsUseTheViewersImagesAndFollowChanges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, f := newMem(), newTpl()
	s := boardsService(m, f)
	img, like, weak := uuid.New(), uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{img, like, weak} {
		m.rows[id] = own(domain.Image{ID: id, S3Key: id.String(), Status: domain.StatusIndexed})
	}
	m.hits = []domain.VectorHit{hit(like, 0.8), hit(weak, 0.3)}
	board, err := s.Create(ctx, me(), "  Kampagne  ")
	if err != nil || board.Name != "Kampagne" {
		t.Fatalf("%+v %v", board, err)
	}

	changed, stop, err := s.Watch(ctx, me(), board.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if err = s.AddItem(ctx, me(), board.ID, domain.ItemImage, img); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
	case <-time.After(time.Second):
		t.Fatal("a watcher hears of the change")
	}

	sug, err := s.Suggestions(ctx, me(), board.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(sug.Images) != 1 || sug.Images[0].ID != like || len(sug.Templates) != 0 {
		t.Fatalf("suggestions above the floor only: %+v", sug)
	}
	if m.lastScope.Owner != me().String() || !slices.Equal(m.recommended, []string{img.String()}) {
		t.Fatalf("image suggestions come from the viewer's library: %+v %v", m.lastScope, m.recommended)
	}
	if _, _, err = s.Watch(ctx, uuid.New(), board.ID); domain.KindOf(err) != domain.KindNotFound {
		t.Fatalf("a private board cannot be watched by others: %v", err)
	}
}
