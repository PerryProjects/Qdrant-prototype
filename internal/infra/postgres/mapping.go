package postgres

import (
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/infra/postgres/model"
)

// Mapping between the generated persistence models and the domain types.

func imageToDomain(m *model.Image) domain.Image {
	return domain.Image{
		ID: m.ID, OwnerID: m.OwnerID, S3Key: m.S3Key, Filename: m.Filename, ContentType: m.ContentType,
		SizeBytes: m.SizeBytes, Status: domain.ImageStatus(m.Status), Model: m.Model, Error: m.Error,
		CreatedAt: m.CreatedAt, IndexedAt: m.IndexedAt,
	}
}

func imageToModel(i domain.Image) model.Image {
	status := string(i.Status)
	if status == "" {
		status = string(domain.StatusPending)
	}
	return model.Image{
		ID: i.ID, OwnerID: i.OwnerID, S3Key: i.S3Key, Filename: i.Filename, ContentType: i.ContentType,
		SizeBytes: i.SizeBytes, Status: status, Model: i.Model, Error: i.Error,
	}
}

func userToDomain(m *model.User) domain.User {
	return domain.User{
		ID:           m.ID,
		Email:        m.Email,
		PasswordHash: m.PasswordHash,
		Role:         domain.Role(m.Role),
		CreatedAt:    m.CreatedAt,
		DisabledAt:   m.DisabledAt,
	}
}

func userToModel(u domain.User) model.User {
	return model.User{
		ID:           u.ID,
		Email:        u.Email,
		PasswordHash: u.PasswordHash,
		Role:         string(u.Role),
		DisabledAt:   u.DisabledAt,
	}
}

func tokenToDomain(m *model.RefreshToken) domain.RefreshToken {
	return domain.RefreshToken{ID: m.ID, UserID: m.UserID, Hash: m.TokenHash, CreatedAt: m.CreatedAt,
		ExpiresAt: m.ExpiresAt, RevokedAt: m.RevokedAt, ReplacedBy: m.ReplacedBy}
}

func tokenToModel(t domain.RefreshToken) model.RefreshToken {
	return model.RefreshToken{ID: t.ID, UserID: t.UserID, TokenHash: t.Hash, ExpiresAt: t.ExpiresAt}
}
