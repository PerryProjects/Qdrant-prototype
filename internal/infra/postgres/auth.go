package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"gorm.io/gorm"
)

// UserRepo stores accounts.
type UserRepo struct{ db *gorm.DB }

// Create inserts a user; the e-mail must be unique (domain.ErrConflict otherwise).
func (r *UserRepo) Create(ctx context.Context, u domain.User) (domain.User, error) {
	m := userToModel(u)
	if err := r.db.WithContext(ctx).Create(&m).Error; err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			return domain.User{}, domain.NewError(domain.KindConflict, "email_taken", "this e-mail address is already registered").Wrap(err)
		}
		return domain.User{}, fmt.Errorf("postgres: create user: %w", err)
	}
	return m.toDomain(), nil
}

func (r *UserRepo) GetByEmail(ctx context.Context, email string) (domain.User, error) {
	return r.one(ctx, "email = ?", domain.NormalizeEmail(email))
}

func (r *UserRepo) GetByID(ctx context.Context, id uuid.UUID) (domain.User, error) {
	return r.one(ctx, "id = ?", id)
}

func (r *UserRepo) one(ctx context.Context, query string, arg any) (domain.User, error) {
	var m userModel
	if err := r.db.WithContext(ctx).First(&m, query, arg).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return domain.User{}, notFound("user")
		}
		return domain.User{}, fmt.Errorf("postgres: get user: %w", err)
	}
	return m.toDomain(), nil
}

// Count returns the number of users.
func (r *UserRepo) Count(ctx context.Context) (int64, error) {
	var n int64
	if err := r.db.WithContext(ctx).Model(&userModel{}).Count(&n).Error; err != nil {
		return 0, fmt.Errorf("postgres: count users: %w", err)
	}
	return n, nil
}

// RefreshTokenRepo stores the hashes of issued refresh tokens.
type RefreshTokenRepo struct{ db *gorm.DB }

func (r *RefreshTokenRepo) Create(ctx context.Context, t domain.RefreshToken) error {
	m := refreshTokenModel{ID: t.ID, UserID: t.UserID, TokenHash: t.Hash, ExpiresAt: t.ExpiresAt}
	if err := r.db.WithContext(ctx).Create(&m).Error; err != nil {
		return fmt.Errorf("postgres: create refresh token: %w", err)
	}
	return nil
}

func (r *RefreshTokenRepo) GetByHash(ctx context.Context, hash string) (domain.RefreshToken, error) {
	var m refreshTokenModel
	if err := r.db.WithContext(ctx).First(&m, "token_hash = ?", hash).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return domain.RefreshToken{}, notFound("refresh token")
		}
		return domain.RefreshToken{}, fmt.Errorf("postgres: get refresh token: %w", err)
	}
	return m.toDomain(), nil
}

// Rotate atomically revokes the old token and stores its successor. It fails with
// domain.ErrConflict when the old token was already revoked (e.g. by a concurrent refresh).
func (r *RefreshTokenRepo) Rotate(ctx context.Context, oldID uuid.UUID, next domain.RefreshToken) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&refreshTokenModel{}).Where("id = ? AND revoked_at IS NULL", oldID).
			Updates(map[string]any{"revoked_at": gorm.Expr("now()"), "replaced_by": next.ID})
		if res.Error != nil {
			return fmt.Errorf("postgres: revoke refresh token: %w", res.Error)
		}
		if res.RowsAffected == 0 {
			return domain.NewError(domain.KindConflict, "token_used", "refresh token was already used")
		}
		m := refreshTokenModel{ID: next.ID, UserID: next.UserID, TokenHash: next.Hash, ExpiresAt: next.ExpiresAt}
		if err := tx.Create(&m).Error; err != nil {
			return fmt.Errorf("postgres: create refresh token: %w", err)
		}
		return nil
	})
}

// Revoke revokes one token (idempotent).
func (r *RefreshTokenRepo) Revoke(ctx context.Context, id uuid.UUID) error {
	err := r.db.WithContext(ctx).Model(&refreshTokenModel{}).Where("id = ? AND revoked_at IS NULL", id).
		Update("revoked_at", gorm.Expr("now()")).Error
	if err != nil {
		return fmt.Errorf("postgres: revoke refresh token: %w", err)
	}
	return nil
}

// RevokeAllForUser revokes every live token of the user (theft response, password change).
func (r *RefreshTokenRepo) RevokeAllForUser(ctx context.Context, userID uuid.UUID) error {
	err := r.db.WithContext(ctx).Model(&refreshTokenModel{}).Where("user_id = ? AND revoked_at IS NULL", userID).
		Update("revoked_at", gorm.Expr("now()")).Error
	if err != nil {
		return fmt.Errorf("postgres: revoke user tokens: %w", err)
	}
	return nil
}

// DeleteExpired removes tokens that expired before the given time and returns how many.
func (r *RefreshTokenRepo) DeleteExpired(ctx context.Context, before time.Time) (int64, error) {
	res := r.db.WithContext(ctx).Where("expires_at < ?", before).Delete(&refreshTokenModel{})
	if res.Error != nil {
		return 0, fmt.Errorf("postgres: delete expired tokens: %w", res.Error)
	}
	return res.RowsAffected, nil
}
