package postgres

import (
	"time"

	"github.com/google/uuid"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
)

// Persistence models. They mirror the tables created by the SQL migrations and are mapped to and
// from the domain types, so the domain stays free of ORM concerns.

type imageModel struct {
	ID          uuid.UUID  `gorm:"type:uuid;primaryKey"`
	OwnerID     *uuid.UUID `gorm:"type:uuid"`
	S3Key       string     `gorm:"column:s3_key;not null"`
	Filename    *string
	ContentType *string
	SizeBytes   *int64
	Status      string `gorm:"not null"`
	Model       *string
	Error       *string
	CreatedAt   time.Time
	IndexedAt   *time.Time
}

func (imageModel) TableName() string { return "images" }

func (m imageModel) toDomain() domain.Image {
	return domain.Image{
		ID: m.ID, OwnerID: m.OwnerID, S3Key: m.S3Key,
		Filename: deref(m.Filename), ContentType: deref(m.ContentType), SizeBytes: deref(m.SizeBytes),
		Status: domain.ImageStatus(m.Status), Model: deref(m.Model), Error: deref(m.Error),
		CreatedAt: m.CreatedAt, IndexedAt: m.IndexedAt,
	}
}

func imageToModel(i domain.Image) imageModel {
	status := string(i.Status)
	if status == "" {
		status = string(domain.StatusPending)
	}
	return imageModel{
		ID: i.ID, OwnerID: i.OwnerID, S3Key: i.S3Key,
		Filename: &i.Filename, ContentType: &i.ContentType, SizeBytes: &i.SizeBytes,
		Status: status,
	}
}

type userModel struct {
	ID           uuid.UUID `gorm:"type:uuid;primaryKey"`
	Email        string    `gorm:"not null"`
	PasswordHash string    `gorm:"not null"`
	Role         string    `gorm:"not null"`
	CreatedAt    time.Time
	DisabledAt   *time.Time
}

func (userModel) TableName() string { return "users" }

func (m userModel) toDomain() domain.User {
	return domain.User{ID: m.ID, Email: m.Email, PasswordHash: m.PasswordHash, Role: domain.Role(m.Role), CreatedAt: m.CreatedAt, DisabledAt: m.DisabledAt}
}

func userToModel(u domain.User) userModel {
	return userModel{ID: u.ID, Email: u.Email, PasswordHash: u.PasswordHash, Role: string(u.Role), DisabledAt: u.DisabledAt}
}

type refreshTokenModel struct {
	ID         uuid.UUID `gorm:"type:uuid;primaryKey"`
	UserID     uuid.UUID `gorm:"type:uuid;not null"`
	TokenHash  string    `gorm:"not null"`
	CreatedAt  time.Time
	ExpiresAt  time.Time
	RevokedAt  *time.Time
	ReplacedBy *uuid.UUID `gorm:"type:uuid"`
}

func (refreshTokenModel) TableName() string { return "refresh_tokens" }

func (m refreshTokenModel) toDomain() domain.RefreshToken {
	return domain.RefreshToken{ID: m.ID, UserID: m.UserID, Hash: m.TokenHash, CreatedAt: m.CreatedAt,
		ExpiresAt: m.ExpiresAt, RevokedAt: m.RevokedAt, ReplacedBy: m.ReplacedBy}
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}
