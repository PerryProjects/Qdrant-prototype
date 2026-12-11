package service

import (
	"context"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
)

// BoardStore keeps the boards.
type BoardStore interface {
	Favorites(ctx context.Context, owner uuid.UUID, name string) (domain.Board, error)
	List(ctx context.Context, owner uuid.UUID) ([]domain.Board, error)
	Create(ctx context.Context, owner uuid.UUID, name string) (domain.Board, error)
	Get(ctx context.Context, id uuid.UUID) (domain.Board, error)
	Update(ctx context.Context, id uuid.UUID, name *string, shared *bool) error
	Delete(ctx context.Context, id uuid.UUID) error
	AddItem(ctx context.Context, board uuid.UUID, kind domain.ItemKind, item uuid.UUID) error
	RemoveItem(ctx context.Context, board uuid.UUID, kind domain.ItemKind, item uuid.UUID) error
}

// Boards are the users' collections of templates and images, with suggestions of more like them.
type Boards struct {
	Store BoardStore
	// Templates is nil when the sidecar has no text model; boards then hold images only.
	Templates *Templates
	Images    *Search
	Log       *zap.SugaredLogger

	changes changes
}

const (
	favoritesName  = "Favoriten"
	maxBoardName   = 80
	maxBoards      = 100
	maxBoardItems  = 500
	suggestionSize = 12
	// suggestionExamples: suggestions come from the newest items only; older ones matter less and slow the query.
	suggestionExamples = 32
)

// BoardView is a board with what is on it, ready to show.
type BoardView struct {
	Board     domain.Board
	Templates []TemplateHit
	Images    []ImageView
	// Mine reports whether the viewer owns the board (only the owner changes it).
	Mine bool
}

// Suggestions are templates and images like the ones on a board. Image suggestions come from the viewer's own
// library, also on someone else's shared board.
type Suggestions struct {
	Templates []TemplateHit
	Images    []Hit
}

// List returns the owner's boards, the favourites board (created on first use) first.
func (s *Boards) List(ctx context.Context, owner uuid.UUID) ([]domain.Board, error) {
	if _, err := s.Store.Favorites(ctx, owner, favoritesName); err != nil {
		return nil, err
	}
	return s.Store.List(ctx, owner)
}

// Create adds a board.
func (s *Boards) Create(ctx context.Context, owner uuid.UUID, name string) (domain.Board, error) {
	name, err := boardName(name)
	if err != nil {
		return domain.Board{}, err
	}
	boards, err := s.Store.List(ctx, owner)
	if err != nil {
		return domain.Board{}, err
	}
	if len(boards) >= maxBoards {
		return domain.Board{}, domain.NewError(domain.KindConflict, "too_many_boards", "at most 100 boards")
	}
	return s.Store.Create(ctx, owner, name)
}

// Update renames a board and/or shares or unshares it (nil = unchanged). The favourites keep their name.
func (s *Boards) Update(ctx context.Context, owner, id uuid.UUID, name *string, shared *bool) (domain.Board, error) {
	b, err := s.owned(ctx, owner, id)
	if err != nil {
		return domain.Board{}, err
	}
	if name != nil {
		if b.Favorites {
			return domain.Board{}, domain.NewError(
				domain.KindInvalid,
				"invalid_input",
				"the favourites keep their name",
			)
		}
		n, nerr := boardName(*name)
		if nerr != nil {
			return domain.Board{}, nerr
		}
		name = &n
	}
	if err = s.Store.Update(ctx, id, name, shared); err != nil {
		return domain.Board{}, err
	}
	s.changes.publish(id)
	return s.Store.Get(ctx, id)
}

// Delete removes a board; the favourites cannot be removed.
func (s *Boards) Delete(ctx context.Context, owner, id uuid.UUID) error {
	b, err := s.owned(ctx, owner, id)
	if err != nil {
		return err
	}
	if b.Favorites {
		return domain.NewError(domain.KindInvalid, "invalid_input", "the favourites cannot be deleted")
	}
	if err = s.Store.Delete(ctx, id); err != nil {
		return err
	}
	s.changes.publish(id)
	return nil
}

// Get returns a board for its owner, or for anyone signed in when it is shared.
func (s *Boards) Get(ctx context.Context, viewer, id uuid.UUID) (BoardView, error) {
	b, err := s.readable(ctx, viewer, id)
	if err != nil {
		return BoardView{}, err
	}
	v := BoardView{Board: b, Mine: b.OwnerID == viewer, Templates: []TemplateHit{}, Images: []ImageView{}}
	if ids := b.IDs(domain.ItemTemplate); len(ids) > 0 && s.Templates != nil {
		found := make([]domain.VectorHit, len(ids))
		for i, id := range ids {
			found[i] = domain.VectorHit{ID: id.String()}
		}
		if v.Templates, err = s.Templates.hits(ctx, found); err != nil {
			return BoardView{}, err
		}
	}
	if v.Images, err = s.images(ctx, b); err != nil {
		return BoardView{}, err
	}
	return v, nil
}

// images returns the board's images that still belong to its owner, newest first.
func (s *Boards) images(ctx context.Context, b domain.Board) ([]ImageView, error) {
	ids := b.IDs(domain.ItemImage)
	out := []ImageView{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.Images.Images.GetMany(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		img, ok := rows[id]
		if !ok || !ownedBy(img, b.OwnerID) {
			continue
		}
		url, perr := s.Images.Blobs.PresignGet(ctx, img.S3Key, s.Images.presignTTL)
		if perr != nil {
			return nil, domain.NewError(domain.KindUnavailable, "storage_unavailable", "could not create a download URL").
				Wrap(perr)
		}
		out = append(out, ImageView{Image: img, URL: url})
	}
	return out, nil
}

// AddItem puts a template or one of the owner's images on the owner's board.
func (s *Boards) AddItem(ctx context.Context, owner, id uuid.UUID, kind domain.ItemKind, item uuid.UUID) error {
	b, err := s.owned(ctx, owner, id)
	if err != nil {
		return err
	}
	if len(b.Items) >= maxBoardItems {
		return domain.NewError(domain.KindConflict, "board_full", "a board holds at most 500 items")
	}
	switch kind {
	case domain.ItemTemplate:
		if s.Templates == nil {
			return errNoTemplateLibrary
		}
		if _, err = s.Templates.Templates.Get(ctx, item); err != nil {
			return err
		}
	case domain.ItemImage:
		rows, gerr := s.Images.Images.GetMany(ctx, []uuid.UUID{item})
		if gerr != nil {
			return gerr
		}
		if img, ok := rows[item]; !ok || !ownedBy(img, owner) {
			return domain.NewError(domain.KindNotFound, "not_found", "image not found")
		}
	default:
		return domain.NewError(domain.KindInvalid, "invalid_input", "kind must be template or image")
	}
	if err = s.Store.AddItem(ctx, id, kind, item); err != nil {
		return err
	}
	s.changes.publish(id)
	return nil
}

// RemoveItem takes an item off the owner's board.
func (s *Boards) RemoveItem(ctx context.Context, owner, id uuid.UUID, kind domain.ItemKind, item uuid.UUID) error {
	if _, err := s.owned(ctx, owner, id); err != nil {
		return err
	}
	if err := s.Store.RemoveItem(ctx, id, kind, item); err != nil {
		return err
	}
	s.changes.publish(id)
	return nil
}

// Suggestions returns templates and images like the newest ones on the board, without what is on it already.
func (s *Boards) Suggestions(ctx context.Context, viewer, id uuid.UUID) (Suggestions, error) {
	b, err := s.readable(ctx, viewer, id)
	if err != nil {
		return Suggestions{}, err
	}
	out := Suggestions{Templates: []TemplateHit{}, Images: []Hit{}}
	if ids := newest(b.IDs(domain.ItemTemplate)); len(ids) > 0 && s.Templates != nil {
		if out.Templates, err = s.Templates.Recommend(ctx, ids, suggestionSize); err != nil {
			return Suggestions{}, err
		}
	}
	if ids := newest(b.IDs(domain.ItemImage)); len(ids) > 0 {
		if out.Images, err = s.Images.recommend(ctx, viewer, ids, suggestionSize); err != nil {
			return Suggestions{}, err
		}
	}
	return out, nil
}

func newest(ids []uuid.UUID) []uuid.UUID { return ids[:min(len(ids), suggestionExamples)] }

// Watch returns a channel that receives a value after every change of the board (buffered: changes in quick
// succession arrive as one) and a function that ends the watch. The viewer must be allowed to read the board.
func (s *Boards) Watch(ctx context.Context, viewer, id uuid.UUID) (<-chan struct{}, func(), error) {
	if _, err := s.readable(ctx, viewer, id); err != nil {
		return nil, nil, err
	}
	ch, cancel := s.changes.subscribe(id)
	return ch, cancel, nil
}

// owned returns the board if the user owns it; someone else's board is "not found" unless it is shared, then
// "forbidden".
func (s *Boards) owned(ctx context.Context, owner, id uuid.UUID) (domain.Board, error) {
	b, err := s.readable(ctx, owner, id)
	if err != nil {
		return domain.Board{}, err
	}
	if b.OwnerID != owner {
		return domain.Board{}, domain.NewError(domain.KindForbidden, "forbidden", "only the owner changes a board")
	}
	return b, nil
}

func (s *Boards) readable(ctx context.Context, viewer, id uuid.UUID) (domain.Board, error) {
	b, err := s.Store.Get(ctx, id)
	if err != nil {
		return domain.Board{}, err
	}
	if b.OwnerID != viewer && !b.Shared {
		return domain.Board{}, domain.NewError(domain.KindNotFound, "not_found", "board not found")
	}
	return b, nil
}

func boardName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > maxBoardName {
		return "", domain.NewError(domain.KindInvalid, "invalid_input", "the name must have 1 to 80 characters")
	}
	return name, nil
}

var errNoTemplateLibrary = domain.NewError(domain.KindUnavailable, "templates_unavailable",
	"the template search is not set up (the embedding sidecar has no text model)")

// changes tells the watchers of a board about its changes.
//
// ponytail: in process, so a change made through one API replica reaches only the watchers on that replica; with
// several replicas use Postgres LISTEN/NOTIFY.
type changes struct {
	mu   sync.Mutex
	subs map[uuid.UUID]map[chan struct{}]struct{}
}

func (c *changes) subscribe(id uuid.UUID) (chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.subs == nil {
		c.subs = map[uuid.UUID]map[chan struct{}]struct{}{}
	}
	if c.subs[id] == nil {
		c.subs[id] = map[chan struct{}]struct{}{}
	}
	c.subs[id][ch] = struct{}{}
	return ch, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.subs[id], ch)
		if len(c.subs[id]) == 0 {
			delete(c.subs, id)
		}
	}
}

func (c *changes) publish(id uuid.UUID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for ch := range c.subs[id] {
		select {
		case ch <- struct{}{}:
		default: // a change is pending already
		}
	}
}
