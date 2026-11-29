package postgres

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/infra/postgres/model"
	"github.com/perryprojects/qdrant-prototype/internal/infra/postgres/query"
)

// valuers converts IDs for the generated IN conditions.
func valuers(ids []uuid.UUID) []driver.Valuer {
	out := make([]driver.Valuer, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}

// UserRepo stores accounts.
type UserRepo struct{ q *query.Query }

// Create inserts a user; the e-mail must be unique (domain.ErrConflict otherwise).
func (r *UserRepo) Create(ctx context.Context, u domain.User) (domain.User, error) {
	m := userToModel(u)
	if err := r.q.User.WithContext(ctx).Create(&m); err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			return domain.User{}, domain.NewError(domain.KindConflict, "email_taken", "this e-mail address is already registered").
				Wrap(err)
		}
		return domain.User{}, fmt.Errorf("postgres: create user: %w", err)
	}
	return userToDomain(&m), nil
}

func (r *UserRepo) GetByEmail(ctx context.Context, email string) (domain.User, error) {
	return r.one(ctx, r.q.User.WithContext(ctx).Where(r.q.User.Email.Eq(domain.NormalizeEmail(email))).First)
}

func (r *UserRepo) GetByID(ctx context.Context, id uuid.UUID) (domain.User, error) {
	return r.one(ctx, r.q.User.WithContext(ctx).Where(r.q.User.ID.Eq(id)).First)
}

// FirstAdmin returns the administrator created first (the owner of imported images).
func (r *UserRepo) FirstAdmin(ctx context.Context) (domain.User, error) {
	u := r.q.User
	return r.one(ctx, u.WithContext(ctx).Where(u.Role.Eq(string(domain.RoleAdmin))).Order(u.CreatedAt, u.ID).First)
}

func (r *UserRepo) one(_ context.Context, first func() (*model.User, error)) (domain.User, error) {
	m, err := first()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.User{}, notFound("user")
	}
	if err != nil {
		return domain.User{}, fmt.Errorf("postgres: get user: %w", err)
	}
	return userToDomain(m), nil
}

// Count returns the number of users.
func (r *UserRepo) Count(ctx context.Context) (int64, error) {
	n, err := r.q.User.WithContext(ctx).Count()
	if err != nil {
		return 0, fmt.Errorf("postgres: count users: %w", err)
	}
	return n, nil
}

// RefreshTokenRepo stores the hashes of issued refresh tokens.
type RefreshTokenRepo struct{ q *query.Query }

func (r *RefreshTokenRepo) Create(ctx context.Context, t domain.RefreshToken) error {
	m := tokenToModel(t)
	if err := r.q.RefreshToken.WithContext(ctx).Create(&m); err != nil {
		return fmt.Errorf("postgres: create refresh token: %w", err)
	}
	return nil
}

func (r *RefreshTokenRepo) GetByHash(ctx context.Context, hash string) (domain.RefreshToken, error) {
	m, err := r.q.RefreshToken.WithContext(ctx).Where(r.q.RefreshToken.TokenHash.Eq(hash)).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.RefreshToken{}, notFound("refresh token")
	}
	if err != nil {
		return domain.RefreshToken{}, fmt.Errorf("postgres: get refresh token: %w", err)
	}
	return tokenToDomain(m), nil
}

// Rotate atomically revokes the old token and stores its successor. It fails with domain.ErrConflict
// when the old token was already revoked (e.g. by a concurrent refresh, possibly on another replica).
func (r *RefreshTokenRepo) Rotate(ctx context.Context, oldID uuid.UUID, next domain.RefreshToken) error {
	return r.q.Transaction(func(tx *query.Query) error {
		t := tx.RefreshToken
		res, err := t.WithContext(ctx).Where(t.ID.Eq(oldID), t.RevokedAt.IsNull()).
			Updates(map[string]any{"revoked_at": gorm.Expr("now()"), "replaced_by": next.ID})
		if err != nil {
			return fmt.Errorf("postgres: revoke refresh token: %w", err)
		}
		if res.RowsAffected == 0 {
			return domain.NewError(domain.KindConflict, "token_used", "refresh token was already used")
		}
		m := tokenToModel(next)
		if err = t.WithContext(ctx).Create(&m); err != nil {
			return fmt.Errorf("postgres: create refresh token: %w", err)
		}
		return nil
	})
}

// Revoke revokes one token (idempotent).
func (r *RefreshTokenRepo) Revoke(ctx context.Context, id uuid.UUID) error {
	t := r.q.RefreshToken
	if _, err := t.WithContext(ctx).
		Where(t.ID.Eq(id), t.RevokedAt.IsNull()).
		Update(t.RevokedAt, gorm.Expr("now()")); err != nil {
		return fmt.Errorf("postgres: revoke refresh token: %w", err)
	}
	return nil
}

// RevokeAllForUser revokes every live token of the user (theft response).
func (r *RefreshTokenRepo) RevokeAllForUser(ctx context.Context, userID uuid.UUID) error {
	t := r.q.RefreshToken
	if _, err := t.WithContext(ctx).
		Where(t.UserID.Eq(userID), t.RevokedAt.IsNull()).
		Update(t.RevokedAt, gorm.Expr("now()")); err != nil {
		return fmt.Errorf("postgres: revoke user tokens: %w", err)
	}
	return nil
}

// DeleteExpired removes tokens that expired before the given time and returns how many.
func (r *RefreshTokenRepo) DeleteExpired(ctx context.Context, before time.Time) (int64, error) {
	t := r.q.RefreshToken
	res, err := t.WithContext(ctx).Where(t.ExpiresAt.Lt(before)).Delete()
	if err != nil {
		return 0, fmt.Errorf("postgres: delete expired tokens: %w", err)
	}
	return res.RowsAffected, nil
}
