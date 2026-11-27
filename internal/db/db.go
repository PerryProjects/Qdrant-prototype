// Package db holds the Postgres access: migrations and the image repository.
package db

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

const (
	StatusPending = "pending"
	StatusIndexed = "indexed"
	StatusFailed  = "failed"
)

// ErrNotFound is returned when no row matches.
var ErrNotFound = errors.New("db: not found")

type Image struct {
	ID          uuid.UUID
	S3Key       string
	Filename    string
	ContentType string
	SizeBytes   int64
	Status      string
	Model       string
	Error       string
	CreatedAt   time.Time
	IndexedAt   *time.Time
}

type DB struct{ pool *pgxpool.Pool }

func Connect(ctx context.Context, url string) (*DB, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("db: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("db: ping: %w", err)
	}
	return &DB{pool: pool}, nil
}

func (d *DB) Close()                         { d.pool.Close() }
func (d *DB) Ping(ctx context.Context) error { return d.pool.Ping(ctx) }

// Migrate applies the embedded SQL migrations in file-name order. It is safe to call from several
// processes at once (serialized by an advisory lock).
func (d *DB) Migrate(ctx context.Context) error {
	conn, err := d.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("db: migrate: %w", err)
	}
	defer conn.Release()
	const lockID = 7_262_001 // arbitrary, app-wide constant
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", lockID); err != nil {
		return fmt.Errorf("db: migrate lock: %w", err)
	}
	defer conn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1)", lockID) //nolint:errcheck

	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (name text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return fmt.Errorf("db: migrate: %w", err)
	}
	entries, err := migrationFS.ReadDir("migrations")
	if err != nil {
		return err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		var done bool
		if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE name=$1)", name).Scan(&done); err != nil {
			return fmt.Errorf("db: migrate: %w", err)
		}
		if done {
			continue
		}
		sqlText, err := migrationFS.ReadFile("migrations/" + name)
		if err != nil {
			return err
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, string(sqlText)); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("db: migration %s: %w", name, err)
		}
		if _, err := tx.Exec(ctx, "INSERT INTO schema_migrations(name) VALUES ($1)", name); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
	}
	return nil
}

const imageCols = `id, s3_key, COALESCE(filename,''), COALESCE(content_type,''), COALESCE(size_bytes,0),
	status, COALESCE(model,''), COALESCE(error,''), created_at, indexed_at`

func scanImage(row pgx.Row) (Image, error) {
	var im Image
	err := row.Scan(&im.ID, &im.S3Key, &im.Filename, &im.ContentType, &im.SizeBytes,
		&im.Status, &im.Model, &im.Error, &im.CreatedAt, &im.IndexedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return im, ErrNotFound
	}
	return im, err
}

// Insert adds a new pending image.
func (d *DB) Insert(ctx context.Context, im Image) error {
	_, err := d.pool.Exec(ctx,
		`INSERT INTO images (id, s3_key, filename, content_type, size_bytes) VALUES ($1,$2,$3,$4,$5)`,
		im.ID, im.S3Key, im.Filename, im.ContentType, im.SizeBytes)
	return err
}

// UpsertByKey registers an existing S3 object (idempotent on s3_key) and returns its row.
func (d *DB) UpsertByKey(ctx context.Context, im Image) (Image, error) {
	return scanImage(d.pool.QueryRow(ctx,
		`INSERT INTO images (id, s3_key, filename, content_type, size_bytes) VALUES ($1,$2,$3,$4,$5)
		 ON CONFLICT (s3_key) DO UPDATE SET s3_key = EXCLUDED.s3_key
		 RETURNING `+imageCols,
		im.ID, im.S3Key, im.Filename, im.ContentType, im.SizeBytes))
}

func (d *DB) Get(ctx context.Context, id uuid.UUID) (Image, error) {
	return scanImage(d.pool.QueryRow(ctx, `SELECT `+imageCols+` FROM images WHERE id=$1`, id))
}

// GetMany returns the rows for the given IDs, keyed by ID. Missing IDs are simply absent.
func (d *DB) GetMany(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]Image, error) {
	out := make(map[uuid.UUID]Image, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT `+imageCols+` FROM images WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		im, err := scanImage(rows)
		if err != nil {
			return nil, err
		}
		out[im.ID] = im
	}
	return out, rows.Err()
}

func (d *DB) MarkIndexed(ctx context.Context, id uuid.UUID, model string) error {
	_, err := d.pool.Exec(ctx,
		`UPDATE images SET status='indexed', model=$2, error=NULL, indexed_at=now() WHERE id=$1`, id, model)
	return err
}

func (d *DB) MarkFailed(ctx context.Context, id uuid.UUID, msg string) error {
	if len(msg) > 1000 {
		msg = msg[:1000]
	}
	_, err := d.pool.Exec(ctx, `UPDATE images SET status='failed', error=$2 WHERE id=$1`, id, msg)
	return err
}

// ListIDs pages through image IDs in ascending order. If onlyUnindexed is set, only pending and
// failed images are returned.
func (d *DB) ListIDs(ctx context.Context, onlyUnindexed bool, after uuid.UUID, limit int) ([]uuid.UUID, error) {
	q := `SELECT id FROM images WHERE id > $1`
	if onlyUnindexed {
		q += ` AND status <> 'indexed'`
	}
	rows, err := d.pool.Query(ctx, q+` ORDER BY id LIMIT $2`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Stats returns the number of images per status.
func (d *DB) Stats(ctx context.Context) (map[string]int, error) {
	rows, err := d.pool.Query(ctx, `SELECT status, count(*) FROM images GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{StatusPending: 0, StatusIndexed: 0, StatusFailed: 0}
	for rows.Next() {
		var s string
		var n int
		if err := rows.Scan(&s, &n); err != nil {
			return nil, err
		}
		out[s] = n
	}
	return out, rows.Err()
}
