package postgres

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"iter"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"gorm.io/gen/field"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/infra/postgres/query"
)

const (
	maxErrorLen = 1000 // stored failure messages are truncated to this many bytes
	maxPageSize = 100
)

// ImageRepo stores images and their indexing state.
type ImageRepo struct{ q *query.Query }

func notFound(what string) error {
	return domain.NewError(domain.KindNotFound, "not_found", what+" not found")
}

// Insert adds a new pending image.
func (r *ImageRepo) Insert(ctx context.Context, im domain.Image) error {
	m := imageToModel(im)
	if err := r.q.Image.WithContext(ctx).Create(&m); err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			return domain.NewError(domain.KindConflict, "image_exists", "an image with this key already exists").
				Wrap(err)
		}
		return fmt.Errorf("postgres: insert image: %w", err)
	}
	return nil
}

// UpsertByKey registers an existing S3 object (idempotent on s3_key) and returns its row.
func (r *ImageRepo) UpsertByKey(ctx context.Context, im domain.Image) (domain.Image, error) {
	m := imageToModel(im)
	err := r.q.Image.WithContext(ctx).Clauses(
		clause.OnConflict{
			Columns: []clause.Column{{Name: "s3_key"}},
			DoUpdates: clause.AssignmentColumns(
				[]string{"s3_key"},
			), // s3_key = EXCLUDED.s3_key: a no-op that makes RETURNING work
		},
		clause.Returning{},
	).Create(&m)
	if err != nil {
		return domain.Image{}, fmt.Errorf("postgres: upsert image: %w", err)
	}
	return imageToDomain(&m), nil
}

func (r *ImageRepo) Get(ctx context.Context, id uuid.UUID) (domain.Image, error) {
	m, err := r.q.Image.WithContext(ctx).Where(r.q.Image.ID.Eq(id)).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.Image{}, notFound("image")
	}
	if err != nil {
		return domain.Image{}, fmt.Errorf("postgres: get image: %w", err)
	}
	return imageToDomain(m), nil
}

// GetMany returns the rows for the given IDs, keyed by ID. Missing IDs are simply absent.
func (r *ImageRepo) GetMany(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]domain.Image, error) {
	out := make(map[uuid.UUID]domain.Image, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	ms, err := r.q.Image.WithContext(ctx).Where(r.q.Image.ID.In(valuers(ids)...)).Find()
	if err != nil {
		return nil, wrap("get images", err)
	}
	for _, m := range ms {
		out[m.ID] = imageToDomain(m)
	}
	return out, nil
}

// MarkIndexed marks all images as indexed by model in one statement.
func (r *ImageRepo) MarkIndexed(ctx context.Context, ids []uuid.UUID, model string) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := r.q.Image.WithContext(ctx).Where(r.q.Image.ID.In(valuers(ids)...)).Updates(map[string]any{
		"status": string(domain.StatusIndexed), "model": model, "error": "", "indexed_at": gorm.Expr("now()"),
	})
	if err != nil {
		return wrap("mark indexed", err)
	}
	return nil
}

// failureText makes a message storable in a text column: PostgreSQL rejects NUL bytes and invalid UTF-8,
// and a cut in the middle of a multi-byte character would produce invalid UTF-8, which would make the whole
// status update fail and leave the image pending for good.
func failureText(msg string) string {
	msg = strings.ToValidUTF8(strings.ReplaceAll(msg, "\x00", ""), "\uFFFD")
	if len(msg) > maxErrorLen {
		cut := maxErrorLen
		for cut > 0 && !utf8.RuneStart(msg[cut]) {
			cut--
		}
		msg = msg[:cut]
	}
	return msg
}

// MarkFailed records that indexing the image failed, with a message shown to users.
func (r *ImageRepo) MarkFailed(ctx context.Context, id uuid.UUID, msg string) error {
	msg = failureText(msg)
	_, err := r.q.Image.WithContext(ctx).Where(r.q.Image.ID.Eq(id)).
		Updates(map[string]any{"status": string(domain.StatusFailed), "error": msg})
	if err != nil {
		return wrap("mark failed", err)
	}
	return nil
}

// cursor is the opaque keyset position of the library listing.
type cursor struct {
	createdAt time.Time
	id        uuid.UUID
}

func encodeCursor(c cursor) string {
	return base64.RawURLEncoding.EncodeToString(
		[]byte(c.createdAt.UTC().Format(time.RFC3339Nano) + "|" + c.id.String()),
	)
}

var errBadCursor = domain.NewError(domain.KindInvalid, "invalid_cursor", "the pagination cursor is invalid")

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

// List returns the images of owner newest first. after is the opaque cursor from a previous call ("" for the first
// page); next is empty on the last page.
func (r *ImageRepo) List(
	ctx context.Context,
	owner uuid.UUID,
	limit int,
	after string,
) ([]domain.Image, string, error) {
	limit = min(max(limit, 1), maxPageSize)
	i := r.q.Image
	q := i.WithContext(ctx).
		Where(i.OwnerID.Eq(owner)).
		Order(i.CreatedAt.Desc(), i.ID.Desc()).
		Limit(limit + 1)
		// one extra row tells whether there is a next page
	if after != "" {
		c, err := decodeCursor(after)
		if err != nil {
			return nil, "", err
		}
		// (created_at, id) < cursor. The first condition lets Postgres start the index scan at the cursor; the
		// second only decides between rows of the same created_at.
		q = q.Where(i.CreatedAt.Lte(c.createdAt), field.Or(i.CreatedAt.Lt(c.createdAt), i.ID.Lt(c.id)))
	}
	ms, err := q.Find()
	if err != nil {
		return nil, "", fmt.Errorf("postgres: list images: %w", err)
	}
	var next string
	if len(ms) > limit {
		ms = ms[:limit]
		next = encodeCursor(cursor{createdAt: ms[limit-1].CreatedAt, id: ms[limit-1].ID})
	}
	items := make([]domain.Image, len(ms))
	for k, m := range ms {
		items[k] = imageToDomain(m)
	}
	return items, next, nil
}

// IDs iterates over all image IDs in ascending order, fetching them in pages. With onlyUnindexed only
// pending and failed images are returned.
func (r *ImageRepo) IDs(ctx context.Context, onlyUnindexed bool) iter.Seq2[uuid.UUID, error] {
	const page = 500
	return func(yield func(uuid.UUID, error) bool) {
		i := r.q.Image
		after := uuid.Nil
		for {
			q := i.WithContext(ctx).Where(i.ID.Gt(after)).Order(i.ID).Limit(page)
			if onlyUnindexed {
				q = q.Where(i.Status.Neq(string(domain.StatusIndexed)))
			}
			var ids []uuid.UUID
			if err := q.Pluck(i.ID, &ids); err != nil {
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
	i := r.q.Image
	var rows []struct {
		Status string
		N      int
	}
	if err := i.WithContext(ctx).Select(i.Status, i.ID.Count().As("n")).Group(i.Status).Scan(&rows); err != nil {
		return nil, fmt.Errorf("postgres: stats: %w", err)
	}
	out := map[domain.ImageStatus]int{domain.StatusPending: 0, domain.StatusIndexed: 0, domain.StatusFailed: 0}
	for _, row := range rows {
		out[domain.ImageStatus(row.Status)] = row.N
	}
	return out, nil
}

// ClaimStuck picks up to limit pending images that were created before createdBefore and not claimed since
// claimedBefore (or never), marks them as claimed now and returns their IDs, oldest first. Rows another replica is
// claiming at the same moment are skipped, so concurrent callers never get the same image.
func (r *ImageRepo) ClaimStuck(
	ctx context.Context,
	createdBefore, claimedBefore time.Time,
	limit int,
) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	err := r.q.Transaction(func(tx *query.Query) error {
		i := tx.Image
		rows, err := i.WithContext(ctx).
			Select(i.ID).
			Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
			Where(
				i.Status.Eq(string(domain.StatusPending)),
				i.CreatedAt.Lt(createdBefore),
				field.Or(i.QueuedAt.IsNull(), i.QueuedAt.Lt(claimedBefore)),
			).
			Order(i.CreatedAt).
			Limit(limit).
			Find()
		if err != nil || len(rows) == 0 {
			return err
		}
		ids = make([]uuid.UUID, len(rows))
		for k, row := range rows {
			ids[k] = row.ID
		}
		_, err = i.WithContext(ctx).Where(i.ID.In(valuers(ids)...)).Update(i.QueuedAt, time.Now())
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("postgres: claim stuck images: %w", err)
	}
	return ids, nil
}

// ReleaseClaim undoes ClaimStuck for images whose job could not be queued, so the next ClaimStuck takes them again.
func (r *ImageRepo) ReleaseClaim(ctx context.Context, ids []uuid.UUID) error {
	if len(ids) == 0 {
		return nil
	}
	i := r.q.Image
	if _, err := i.WithContext(ctx).Where(i.ID.In(valuers(ids)...)).UpdateSimple(i.QueuedAt.Null()); err != nil {
		return fmt.Errorf("postgres: release claimed images: %w", err)
	}
	return nil
}
