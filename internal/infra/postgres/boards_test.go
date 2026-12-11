package postgres_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
)

func TestBoardsKeepTheirItemsAndOneFavoritesPerUser(t *testing.T) {
	t.Parallel()
	st, _, ctx := setup(t)
	repo := st.Boards()
	owner := newUser(t, st, domain.RoleUser)

	fav, err := repo.Favorites(ctx, owner, "Favoriten")
	if err != nil || !fav.Favorites || fav.Name != "Favoriten" || len(fav.Items) != 0 {
		t.Fatalf("%+v %v", fav, err)
	}
	again, err := repo.Favorites(ctx, owner, "Favoriten")
	if err != nil || again.ID != fav.ID {
		t.Fatalf("one favourites board per user: %+v %v", again, err)
	}
	board, err := repo.Create(ctx, owner, "Sommer")
	if err != nil {
		t.Fatal(err)
	}
	first, second := uuid.New(), uuid.New()
	for _, it := range []struct {
		kind domain.ItemKind
		id   uuid.UUID
	}{{domain.ItemTemplate, first}, {domain.ItemImage, second}, {domain.ItemTemplate, first}} {
		if err = repo.AddItem(ctx, board.ID, it.kind, it.id); err != nil {
			t.Fatal(err)
		}
	}
	shared, name := true, "Sommer 2026"
	if err = repo.Update(ctx, board.ID, &name, &shared); err != nil {
		t.Fatal(err)
	}
	got, err := repo.Get(ctx, board.ID)
	if err != nil || got.Name != name || !got.Shared || len(got.Items) != 2 || got.Items[0].ID != second ||
		!got.UpdatedAt.After(board.UpdatedAt) {
		t.Fatalf("items newest first, no doubles: %+v %v", got, err)
	}
	if err = repo.RemoveItem(ctx, board.ID, domain.ItemImage, second); err != nil {
		t.Fatal(err)
	}
	list, err := repo.List(ctx, owner)
	if err != nil || len(list) != 2 || !list[0].Favorites || len(list[1].Items) != 1 {
		t.Fatalf("favourites first: %+v %v", list, err)
	}
	if err = repo.Delete(ctx, board.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = repo.Get(ctx, board.ID); domain.KindOf(err) != domain.KindNotFound {
		t.Fatalf("%v", err)
	}
}
