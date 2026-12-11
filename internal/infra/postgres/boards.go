package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gen/field"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/infra/postgres/model"
	"github.com/perryprojects/qdrant-prototype/internal/infra/postgres/query"
)

// BoardRepo stores the boards and what is on them.
type BoardRepo struct{ q *query.Query }

// Favorites returns the owner's favourites board, creating it on first use.
func (r *BoardRepo) Favorites(ctx context.Context, owner uuid.UUID, name string) (domain.Board, error) {
	b := r.q.Board
	err := b.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).
		Create(&model.Board{ID: uuid.New(), OwnerID: owner, Name: name, Favorites: true})
	if err != nil {
		return domain.Board{}, wrap("create favourites", err)
	}
	m, err := b.WithContext(ctx).Where(b.OwnerID.Eq(owner), b.Favorites.Is(true)).First()
	if err != nil {
		return domain.Board{}, wrap("get favourites", err)
	}
	return r.withItems(ctx, m)
}

// List returns the owner's boards with their items: the favourites first, then the oldest first.
func (r *BoardRepo) List(ctx context.Context, owner uuid.UUID) ([]domain.Board, error) {
	b := r.q.Board
	ms, err := b.WithContext(ctx).Where(b.OwnerID.Eq(owner)).Order(b.Favorites.Desc(), b.CreatedAt, b.ID).Find()
	if err != nil {
		return nil, wrap("list boards", err)
	}
	ids := make([]uuid.UUID, len(ms))
	for i, m := range ms {
		ids[i] = m.ID
	}
	items, err := r.items(ctx, ids...)
	if err != nil {
		return nil, err
	}
	out := make([]domain.Board, len(ms))
	for i, m := range ms {
		out[i] = boardToDomain(m, items[m.ID])
	}
	return out, nil
}

// Create adds a board.
func (r *BoardRepo) Create(ctx context.Context, owner uuid.UUID, name string) (domain.Board, error) {
	m := &model.Board{ID: uuid.New(), OwnerID: owner, Name: name}
	if err := r.q.Board.WithContext(ctx).Create(m); err != nil {
		return domain.Board{}, wrap("create board", err)
	}
	return r.Get(ctx, m.ID)
}

// Get returns a board with its items.
func (r *BoardRepo) Get(ctx context.Context, id uuid.UUID) (domain.Board, error) {
	b := r.q.Board
	m, err := b.WithContext(ctx).Where(b.ID.Eq(id)).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.Board{}, notFound("board")
	}
	if err != nil {
		return domain.Board{}, wrap("get board", err)
	}
	return r.withItems(ctx, m)
}

// Update renames a board and/or changes whether it is shared (nil = unchanged).
func (r *BoardRepo) Update(ctx context.Context, id uuid.UUID, name *string, shared *bool) error {
	b := r.q.Board
	set := []field.AssignExpr{b.UpdatedAt.Value(time.Now())}
	if name != nil {
		set = append(set, b.Name.Value(*name))
	}
	if shared != nil {
		set = append(set, b.Shared.Value(*shared))
	}
	if _, err := b.WithContext(ctx).Where(b.ID.Eq(id)).UpdateColumnSimple(set...); err != nil {
		return wrap("update board", err)
	}
	return nil
}

// Delete removes a board and its items.
func (r *BoardRepo) Delete(ctx context.Context, id uuid.UUID) error {
	b := r.q.Board
	if _, err := b.WithContext(ctx).Where(b.ID.Eq(id)).Delete(); err != nil {
		return wrap("delete board", err)
	}
	return nil
}

// AddItem puts an item on a board (nothing happens when it is there already).
func (r *BoardRepo) AddItem(ctx context.Context, board uuid.UUID, kind domain.ItemKind, item uuid.UUID) error {
	return r.q.Transaction(func(tx *query.Query) error {
		err := tx.BoardItem.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).
			Create(&model.BoardItem{BoardID: board, Kind: string(kind), ItemID: item})
		if err != nil {
			return wrap("add board item", err)
		}
		return touch(ctx, tx, board)
	})
}

// RemoveItem takes an item off a board.
func (r *BoardRepo) RemoveItem(ctx context.Context, board uuid.UUID, kind domain.ItemKind, item uuid.UUID) error {
	return r.q.Transaction(func(tx *query.Query) error {
		i := tx.BoardItem
		_, err := i.WithContext(ctx).Where(i.BoardID.Eq(board), i.Kind.Eq(string(kind)), i.ItemID.Eq(item)).Delete()
		if err != nil {
			return wrap("remove board item", err)
		}
		return touch(ctx, tx, board)
	})
}

func touch(ctx context.Context, tx *query.Query, board uuid.UUID) error {
	b := tx.Board
	if _, err := b.WithContext(ctx).
		Where(b.ID.Eq(board)).
		UpdateColumnSimple(b.UpdatedAt.Value(time.Now())); err != nil {
		return wrap("touch board", err)
	}
	return nil
}

func (r *BoardRepo) withItems(ctx context.Context, m *model.Board) (domain.Board, error) {
	items, err := r.items(ctx, m.ID)
	if err != nil {
		return domain.Board{}, err
	}
	return boardToDomain(m, items[m.ID]), nil
}

// items returns the items of the boards, newest first.
func (r *BoardRepo) items(ctx context.Context, boards ...uuid.UUID) (map[uuid.UUID][]domain.BoardItem, error) {
	out := map[uuid.UUID][]domain.BoardItem{}
	if len(boards) == 0 {
		return out, nil
	}
	i := r.q.BoardItem
	ms, err := i.WithContext(ctx).Where(i.BoardID.In(valuers(boards)...)).Order(i.AddedAt.Desc(), i.ItemID).Find()
	if err != nil {
		return nil, wrap("board items", err)
	}
	for _, m := range ms {
		out[m.BoardID] = append(out[m.BoardID], domain.BoardItem{
			Kind: domain.ItemKind(m.Kind), ID: m.ItemID, AddedAt: m.AddedAt,
		})
	}
	return out, nil
}

func boardToDomain(m *model.Board, items []domain.BoardItem) domain.Board {
	if items == nil {
		items = []domain.BoardItem{}
	}
	return domain.Board{
		ID: m.ID, OwnerID: m.OwnerID, Name: m.Name, Favorites: m.Favorites, Shared: m.Shared, CreatedAt: m.CreatedAt,
		UpdatedAt: m.UpdatedAt, Items: items,
	}
}
