package postgres

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"iter"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ImageRepo stores images and their indexing state.
type ImageRepo struct{ db *gorm.DB }

func notFound(what string) error {
	return domain.NewError(domain.KindNotFound, "not_found", what+" not found")
}

// Insert adds a new pending image.
func (r *ImageRepo) Insert(ctx context.Context, im domain.Image) error {
	m := imageToModel(im)
	if err := r.db.WithContext(ctx).Create(&m).Error; err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			return domain.NewError(domain.KindConflict, "image_exists", "an image with this key already exists").Wrap(err)
		}
		return fmt.Errorf("postgres: insert image: %w", err)
	}
	return nil
}

// UpsertByKey registers an existing S3 object (idempotent on s3_key) and returns its row.
func (r *ImageRepo) UpsertByKey(ctx context.Context, im domain.Image) (domain.Image, error) {
	m := imageToModel(im)
	err := r.db.WithContext(ctx).Clauses(
		clause.OnConflict{
			Columns:   []clause.Column{{Name: "s3_key"}},
			DoUpdates: clause.Assignments(map[string]any{"s3_key": gorm.Expr("EXCLUDED.s3_key")}), // no-op, makes RETURNING work
		},
		clause.Returning{},
	).Create(&m).Error
	if err != nil {
		return domain.Image{}, fmt.Errorf("postgres: upsert image: %w", err)
	}
	return m.toDomain(), nil
}

func (r *ImageRepo) Get(ctx context.Context, id uuid.UUID) (domain.Image, error) {
	var m imageModel
	if err := r.db.WithContext(ctx).First(&m, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return domain.Image{}, notFound("image")
		}
		return domain.Image{}, fmt.Errorf("postgres: get image: %w", err)
	}
	return m.toDomain(), nil
}

// GetMany returns the rows for the given IDs, keyed by ID. Missing IDs are simply absent.
func (r *ImageRepo) GetMany(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]domain.Image, error) {
	out := make(map[uuid.UUID]domain.Image, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var ms []imageModel
	if err := r.db.WithContext(ctx).Where("id IN ?", ids).Find(&ms).Error; err != nil {
		return nil, fmt.Errorf("postgres: get images: %w", err)
	}
	for _, m := range ms {
		out[m.ID] = m.toDomain()
	}
	return out, nil
}

// MarkIndexed marks all images as indexed by model in one statement.
func (r *ImageRepo) MarkIndexed(ctx context.Context, ids []uuid.UUID, model string) error {
	if len(ids) == 0 {
		return nil
	}
	err := r.db.WithContext(ctx).Model(&imageModel{}).Where("id IN ?", ids).Updates(map[string]any{
		"status": string(domain.StatusIndexed), "model": model, "error": nil, "indexed_at": gorm.Expr("now()"),
	}).Error
	if err != nil {
		return fmt.Errorf("postgres: mark indexed: %w", err)
	}
	return nil
}

func (r *ImageRepo) MarkFailed(ctx context.Context, id uuid.UUID, msg string) error {
	if len(msg) > 1000 {
		msg = msg[:1000]
	}
	err := r.db.WithContext(ctx).Model(&imageModel{}).Where("id = ?", id).
		Updates(map[string]any{"status": string(domain.StatusFailed), "error": msg}).Error
	if err != nil {
		return fmt.Errorf("postgres: mark failed: %w", err)
	}
	return nil
}

// cursor is the opaque keyset position of the library listing.
type cursor struct {
	createdAt time.Time
	id        uuid.UUID
}

func encodeCursor(c cursor) string {
	return base64.RawURLEncoding.EncodeToString([]byte(c.createdAt.UTC().Format(time.RFC3339Nano) + "|" + c.id.String()))
}

func decodeCursor(s string) (cursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return cursor{}, errBadCursor
	}
	ts, id, ok := strings.Cut(string(raw), "|")
	if !ok {
		return cursor{}, errBadCursor
	}
	t, err1 := time.Parse(time.RFC3339Nano, ts)
	u, err2 := uuid.Parse(id)
	if err1 != nil || err2 != nil {
		return cursor{}, errBadCursor
	}
	return cursor{createdAt: t, id: u}, nil
}

var errBadCursor = domain.NewError(domain.KindInvalid, "invalid_cursor", "the pagination cursor is invalid")

// List returns images newest first. after is the opaque cursor from a previous call ("" for the
// first page); next is empty on the last page.
func (r *ImageRepo) List(ctx context.Context, limit int, after string) (items []domain.Image, next string, err error) {
	limit = min(max(limit, 1), 100)
	q := r.db.WithContext(ctx).Order("created_at DESC, id DESC").Limit(limit + 1) // one extra row tells whether there is a next page
	if after != "" {
		c, err := decodeCursor(after)
		if err != nil {
			return nil, "", err
		}
		q = q.Where("(created_at, id) < (?, ?)", c.createdAt, c.id)
	}
	var ms []imageModel
	if err := q.Find(&ms).Error; err != nil {
		return nil, "", fmt.Errorf("postgres: list images: %w", err)
	}
	if len(ms) > limit {
		ms = ms[:limit]
		next = encodeCursor(cursor{createdAt: ms[limit-1].CreatedAt, id: ms[limit-1].ID})
	}
	items = make([]domain.Image, len(ms))
	for i, m := range ms {
		items[i] = m.toDomain()
	}
	return items, next, nil
}

// IDs iterates over all image IDs in ascending order, fetching them in pages. With onlyUnindexed
// only pending and failed images are returned.
func (r *ImageRepo) IDs(ctx context.Context, onlyUnindexed bool) iter.Seq2[uuid.UUID, error] {
	const page = 500
	return func(yield func(uuid.UUID, error) bool) {
		after := uuid.Nil
		for {
			q := r.db.WithContext(ctx).Model(&imageModel{}).Where("id > ?", after).Order("id").Limit(page)
			if onlyUnindexed {
				q = q.Where("status <> ?", string(domain.StatusIndexed))
			}
			var ids []uuid.UUID
			if err := q.Pluck("id", &ids).Error; err != nil {
				yield(uuid.Nil, fmt.Errorf("postgres: list ids: %w", err))
				return
			}
			for _, id := range ids {
				if !yield(id, nil) {
					return
				}
			}
			if len(ids) < page {
				return
			}
			after = ids[len(ids)-1]
		}
	}
}

// Stats returns the number of images per status (all statuses present, possibly zero).
func (r *ImageRepo) Stats(ctx context.Context) (map[domain.ImageStatus]int, error) {
	var rows []struct {
		Status string
		N      int
	}
	if err := r.db.WithContext(ctx).Model(&imageModel{}).Select("status, count(*) AS n").Group("status").Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("postgres: stats: %w", err)
	}
	out := map[domain.ImageStatus]int{domain.StatusPending: 0, domain.StatusIndexed: 0, domain.StatusFailed: 0}
	for _, r := range rows {
		out[domain.ImageStatus(r.Status)] = r.N
	}
	return out, nil
}
