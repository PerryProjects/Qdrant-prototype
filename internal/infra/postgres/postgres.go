// Package postgres is the gorm-based persistence layer. The schema is owned by Atlas (db/schema.sql and
// db/migrations); the models and typed queries in ./model and ./query are generated from the migrated
// database by gorm gen (`task gen:db`).
package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"go.uber.org/zap"
	gormpg "gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/infra/outage"
	"github.com/perryprojects/qdrant-prototype/internal/infra/postgres/query"
)

const (
	defaultMaxOpen     = 25
	defaultMaxIdle     = 5
	defaultMaxLifetime = 30 * time.Minute
	defaultSlowQuery   = 200 * time.Millisecond
)

// Deps are the collaborators of a Store.
type Deps struct {
	Log *zap.SugaredLogger
}

type options struct {
	maxOpen, maxIdle int
	maxLifetime      time.Duration
	slow             time.Duration
}

// Option configures Open.
type Option func(*options)

// WithMaxOpenConns bounds the connection pool. Remember that every replica has its own pool: replicas ×
// this value must stay below Postgres' max_connections.
func WithMaxOpenConns(n int) Option { return func(o *options) { o.maxOpen = n } }

// WithMaxIdleConns sets how many idle connections stay open.
func WithMaxIdleConns(n int) Option { return func(o *options) { o.maxIdle = n } }

// WithConnMaxLifetime recycles connections after d.
func WithConnMaxLifetime(d time.Duration) Option { return func(o *options) { o.maxLifetime = d } }

// WithSlowQueryThreshold logs queries slower than d as warnings.
func WithSlowQueryThreshold(d time.Duration) Option { return func(o *options) { o.slow = d } }

// Store owns the connection pool and hands out the repositories.
type Store struct {
	db *gorm.DB
	q  *query.Query
}

// ErrUnavailable marks a database that cannot take the request right now (unreachable, shutting down, out of
// connections).
var ErrUnavailable = domain.ClassError("postgres: unavailable", domain.ErrBackendDown)

// unavailable reports whether err means the database cannot take the request right now: a network failure, a
// closed connection, a server that is starting up or shutting down (SQLSTATE 57P01-57P03), a failed
// connection (class 08) or no free connection slots (53300).
func unavailable(err error) bool {
	if outage.Connectivity(err) {
		return true
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	return strings.HasPrefix(pgErr.Code, "08") || strings.HasPrefix(pgErr.Code, "57P0") || pgErr.Code == "53300"
}

// wrap names the failed operation and marks outages with ErrUnavailable.
func wrap(op string, err error) error {
	if unavailable(err) {
		return fmt.Errorf("postgres: %s: %w: %w", op, ErrUnavailable, err)
	}
	return fmt.Errorf("postgres: %s: %w", op, err)
}

// Open connects, configures the pool and verifies the connection.
func Open(ctx context.Context, dsn string, deps Deps, opts ...Option) (*Store, error) {
	o := options{
		maxOpen: defaultMaxOpen, maxIdle: defaultMaxIdle, maxLifetime: defaultMaxLifetime, slow: defaultSlowQuery,
	}
	for _, opt := range opts {
		opt(&o)
	}
	db, err := gorm.Open(gormpg.Open(dsn), &gorm.Config{
		// A single statement is already atomic; skipping gorm's implicit transaction per write saves
		// two round trips for every create/update.
		SkipDefaultTransaction: true,
		PrepareStmt:            true,
		TranslateError:         true, // unique violations -> gorm.ErrDuplicatedKey
		NowFunc:                func() time.Time { return time.Now().UTC() },
		Logger:                 &zapLogger{log: deps.Log, slow: o.slow},
	})
	if err != nil {
		return nil, fmt.Errorf("postgres: %w", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, fmt.Errorf("postgres: %w", err)
	}
	sqlDB.SetMaxOpenConns(o.maxOpen)
	sqlDB.SetMaxIdleConns(o.maxIdle)
	sqlDB.SetConnMaxLifetime(o.maxLifetime)
	if err = sqlDB.PingContext(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("postgres: ping: %w", err)
	}
	return &Store{db: db, q: query.Use(db)}, nil
}

// Close closes the pool.
func (s *Store) Close() error {
	sqlDB, err := s.db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

// Ping checks connectivity.
func (s *Store) Ping(ctx context.Context) error {
	sqlDB, err := s.db.DB()
	if err != nil {
		return err
	}
	return sqlDB.PingContext(ctx)
}

func (s *Store) Images() *ImageRepo               { return &ImageRepo{q: s.q} }
func (s *Store) Users() *UserRepo                 { return &UserRepo{q: s.q} }
func (s *Store) RefreshTokens() *RefreshTokenRepo { return &RefreshTokenRepo{q: s.q} }
func (s *Store) RateLimits() *RateLimitRepo       { return &RateLimitRepo{db: s.db} }

// zapLogger adapts gorm's logger to zap. Only errors and slow queries are logged; ErrRecordNotFound and
// ErrDuplicatedKey (a unique violation the repositories turn into a conflict) are normal control flow and
// stay silent.
type zapLogger struct {
	log  *zap.SugaredLogger
	slow time.Duration
}

func (l *zapLogger) LogMode(gormlogger.LogLevel) gormlogger.Interface { return l }
func (l *zapLogger) Info(_ context.Context, msg string, args ...any)  { l.log.Infof(msg, args...) }
func (l *zapLogger) Warn(_ context.Context, msg string, args ...any)  { l.log.Warnf(msg, args...) }
func (l *zapLogger) Error(_ context.Context, msg string, args ...any) { l.log.Errorf(msg, args...) }

// ParamsFilter (gorm's ParamsFilter interface) drops the bound values, so the logged SQL shows $1, $2 ...
// instead of e-mail addresses, password hashes or token hashes.
func (l *zapLogger) ParamsFilter(_ context.Context, sql string, _ ...any) (string, []any) {
	return sql, nil
}

func (l *zapLogger) Trace(_ context.Context, begin time.Time, fc func() (string, int64), err error) {
	elapsed := time.Since(begin)
	switch {
	case err != nil && !errors.Is(err, gorm.ErrRecordNotFound) && !errors.Is(err, gorm.ErrDuplicatedKey):
		sql, rows := fc()
		l.log.Errorw("query failed", "err", err, "elapsed", elapsed, "rows", rows, "sql", sql)
	case l.slow > 0 && elapsed > l.slow:
		sql, rows := fc()
		l.log.Warnw("slow query", "elapsed", elapsed, "rows", rows, "sql", sql)
	}
}
