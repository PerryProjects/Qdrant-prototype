package domain

import (
	"time"

	"github.com/google/uuid"
)

// ItemKind is what a board item is.
type ItemKind string

// The things a board can hold.
const (
	ItemTemplate ItemKind = "template"
	ItemImage    ItemKind = "image"
)

// Board collects templates and images. Every user has one favourites board; a shared board can be read by every
// signed-in user, only its owner changes it.
type Board struct {
	ID        uuid.UUID
	OwnerID   uuid.UUID
	Name      string
	Favorites bool
	Shared    bool
	CreatedAt time.Time
	UpdatedAt time.Time
	Items     []BoardItem // newest first
}

// BoardItem is a template or an image on a board.
type BoardItem struct {
	Kind    ItemKind
	ID      uuid.UUID
	AddedAt time.Time
}

// IDs returns the IDs of the items of a kind, newest first.
func (b Board) IDs(kind ItemKind) []uuid.UUID {
	var out []uuid.UUID
	for _, it := range b.Items {
		if it.Kind == kind {
			out = append(out, it.ID)
		}
	}
	return out
}
