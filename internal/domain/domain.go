// Package domain holds the entities and the error vocabulary shared by all layers. It has no
// dependencies on infrastructure.
package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// ImageStatus is the indexing state of an image.
type ImageStatus string

const (
	StatusPending ImageStatus = "pending"
	StatusIndexed ImageStatus = "indexed"
	StatusFailed  ImageStatus = "failed"
)

// Image is a stored picture and its indexing state.
type Image struct {
	ID          uuid.UUID
	OwnerID     *uuid.UUID // nil for objects registered by the importer
	S3Key       string
	Filename    string
	ContentType string
	SizeBytes   int64
	Status      ImageStatus
	Model       string // embedding model of the vector currently in the vector store
	Error       string // last failure reason when Status == StatusFailed
	CreatedAt   time.Time
	IndexedAt   *time.Time
}

// Role is a user's authorization level.
type Role string

const (
	RoleUser  Role = "user"
	RoleAdmin Role = "admin"
)

// Valid reports whether r is a known role.
func (r Role) Valid() bool { return r == RoleUser || r == RoleAdmin }

// User is an account that can sign in.
type User struct {
	ID           uuid.UUID
	Email        string // stored lower-case
	PasswordHash string
	Role         Role
	CreatedAt    time.Time
	DisabledAt   *time.Time
}

// Disabled reports whether the account may no longer sign in.
func (u User) Disabled() bool { return u.DisabledAt != nil }

// RefreshToken is the server-side record of an opaque refresh token (only its hash is stored).
type RefreshToken struct {
	ID         uuid.UUID
	UserID     uuid.UUID
	Hash       string // hex SHA-256 of the token
	CreatedAt  time.Time
	ExpiresAt  time.Time
	RevokedAt  *time.Time
	ReplacedBy *uuid.UUID
}

// NormalizeEmail lower-cases and trims an e-mail address.
func NormalizeEmail(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// Kind classifies an Error; the transport layer maps it to a status code.
type Kind int

const (
	KindInternal Kind = iota
	KindInvalid
	KindNotFound
	KindUnauthorized
	KindForbidden
	KindConflict
	KindTooLarge
	KindUnsupported
	KindUnavailable
	KindRateLimited
)

// Error is a typed, user-presentable error. Code is a stable machine-readable identifier.
type Error struct {
	Kind    Kind
	Code    string
	Message string
	Err     error // optional cause; never shown to clients
}

// NewError builds an Error.
func NewError(kind Kind, code, message string) *Error {
	return &Error{Kind: kind, Code: code, Message: message}
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %s: %v", e.Code, e.Message, e.Err)
	}
	return e.Code + ": " + e.Message
}

func (e *Error) Unwrap() error { return e.Err }

// Is lets [errors.Is] match an Error against a sentinel such as ErrNotFound: same Kind, sentinel without Code.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Code == "" && t.Kind == e.Kind
}

// Kind sentinels for [errors.Is].
var (
	ErrNotFound     = &Error{Kind: KindNotFound}
	ErrConflict     = &Error{Kind: KindConflict}
	ErrInvalid      = &Error{Kind: KindInvalid}
	ErrUnauthorized = &Error{Kind: KindUnauthorized}
)

// Wrap attaches a cause to a copy of e.
func (e *Error) Wrap(err error) *Error {
	c := *e
	c.Err = err
	return &c
}

// KindOf returns the Kind of err (KindInternal if err is not a domain error).
func KindOf(err error) Kind {
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Kind
	}
	return KindInternal
}
