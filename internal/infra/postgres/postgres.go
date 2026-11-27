// Package postgres is the gorm-based persistence layer. Schema changes are versioned SQL
// migrations (embedded), not AutoMigrate; the gorm models only describe the mapping.
package postgres

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"sort"
	"time"

	"go.uber.org/zap"
	gormpg "gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Deps are the collaborators of a Store.
type Deps struct {
	Log *zap.SugaredLogger
}

type options struct {
	maxOpen, maxIdle int
	maxLifetime      time.Duration
	slow             time.Duration
	prepareStmt      bool
}

// Option configures Open.
type Option func(*options)

// WithMaxOpenConns bounds the connection pool.
func WithMaxOpenConns(n int) Option { return func(o *options) { o.maxOpen = n } }

// WithMaxIdleConns sets how many idle connections stay open.
func WithMaxIdleConns(n int) Option { return func(o *options) { o.maxIdle = n } }

// WithConnMaxLifetime recycles connections after d.
func WithConnMaxLifetime(d time.Duration) Option { return func(o *options) { o.maxLifetime = d } }

// WithSlowQueryThreshold logs queries slower than d as warnings.
func WithSlowQueryThreshold(d time.Duration) Option { return func(o *options) { o.slow = d } }

// WithPreparedStatements toggles gorm's prepared-statement cache (default on).
func WithPreparedStatements(on bool) Option { return func(o *options) { o.prepareStmt = on } }

// Store owns the connection pool and hands out the repositories.
type Store struct {
	db  *gorm.DB
	log *zap.SugaredLogger
}

// Open connects, configures the pool and verifies the connection.
func Open(ctx context.Context, dsn string, deps Deps, opts ...Option) (*Store, error) {
	o := options{maxOpen: 25, maxIdle: 5, maxLifetime: 30 * time.Minute, slow: 200 * time.Millisecond, prepareStmt: true}
	for _, opt := range opts {
		opt(&o)
	}
	db, err := gorm.Open(gormpg.Open(dsn), &gorm.Config{
		// A single statement is already atomic; skipping gorm's implicit transaction per write saves
		// two round trips for every create/update.
		SkipDefaultTransaction: true,
		PrepareStmt:            o.prepareStmt,
		TranslateError:         true, // unique violations -> gorm.ErrDuplicatedKey
		NowFunc:                func() time.Time { return time.Now().UTC() },
		Logger:                 &zapLogger{log: deps.Log, slow: o.slow, level: gormlogger.Warn},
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
	if err := sqlDB.PingContext(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("postgres: ping: %w", err)
	}
	return &Store{db: db, log: deps.Log}, nil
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

func (s *Store) Images() *ImageRepo               { return &ImageRepo{db: s.db} }
func (s *Store) Users() *UserRepo                 { return &UserRepo{db: s.db} }
func (s *Store) RefreshTokens() *RefreshTokenRepo { return &RefreshTokenRepo{db: s.db} }

// Migrate applies pending migrations in file-name order. Safe to run from several processes at once
// (serialized by an advisory lock held on a dedicated connection).
func (s *Store) Migrate(ctx context.Context) error {
	const lockID = 7_262_001 // arbitrary, application-wide constant
	// Migration files contain several statements, which prepared statements cannot run.
	plain := s.db.WithContext(ctx).Session(&gorm.Session{PrepareStmt: false})
	return plain.Connection(func(conn *gorm.DB) error {
		if err := conn.Exec("SELECT pg_advisory_lock(?)", lockID).Error; err != nil {
			return fmt.Errorf("postgres: migrate lock: %w", err)
		}
		defer conn.Session(&gorm.Session{NewDB: true}).Exec("SELECT pg_advisory_unlock(?)", lockID)

		if err := conn.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (name text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`).Error; err != nil {
			return fmt.Errorf("postgres: migrate: %w", err)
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
			if err := conn.Raw("SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE name = ?)", name).Scan(&done).Error; err != nil {
				return fmt.Errorf("postgres: migrate: %w", err)
			}
			if done {
				continue
			}
			sqlText, err := migrationFS.ReadFile("migrations/" + name)
			if err != nil {
				return err
			}
			err = conn.Transaction(func(tx *gorm.DB) error {
				if err := tx.Exec(string(sqlText)).Error; err != nil {
					return err
				}
				return tx.Exec("INSERT INTO schema_migrations (name) VALUES (?)", name).Error
			})
			if err != nil {
				return fmt.Errorf("postgres: migration %s: %w", name, err)
			}
			s.log.Infow("migration applied", "name", name)
		}
		return nil
	})
}

// zapLogger adapts gorm's logger interface to zap. Only errors and slow queries are logged by
// default; ErrRecordNotFound is normal control flow and stays silent.
type zapLogger struct {
	log   *zap.SugaredLogger
	slow  time.Duration
	level gormlogger.LogLevel
}

func (l *zapLogger) LogMode(level gormlogger.LogLevel) gormlogger.Interface {
	c := *l
	c.level = level
	return &c
}
func (l *zapLogger) Info(_ context.Context, msg string, args ...any) {
	if l.level >= gormlogger.Info {
		l.log.Infof(msg, args...)
	}
}
func (l *zapLogger) Warn(_ context.Context, msg string, args ...any) {
	if l.level >= gormlogger.Warn {
		l.log.Warnf(msg, args...)
	}
}
func (l *zapLogger) Error(_ context.Context, msg string, args ...any) {
	if l.level >= gormlogger.Error {
		l.log.Errorf(msg, args...)
	}
}
func (l *zapLogger) Trace(_ context.Context, begin time.Time, fc func() (string, int64), err error) {
	if l.level <= gormlogger.Silent {
		return
	}
	elapsed := time.Since(begin)
	switch {
	case err != nil && !errors.Is(err, gorm.ErrRecordNotFound) && l.level >= gormlogger.Error:
		sqlText, rows := fc()
		l.log.Errorw("query failed", "err", err, "elapsed", elapsed, "rows", rows, "sql", sqlText)
	case l.slow > 0 && elapsed > l.slow && l.level >= gormlogger.Warn:
		sqlText, rows := fc()
		l.log.Warnw("slow query", "elapsed", elapsed, "rows", rows, "sql", sqlText)
	case l.level >= gormlogger.Info:
		sqlText, rows := fc()
		l.log.Debugw("query", "elapsed", elapsed, "rows", rows, "sql", sqlText)
	}
}

// Exec runs a raw SQL statement (maintenance and tests; not used by the application paths).
func (s *Store) Exec(ctx context.Context, sql string, args ...any) error {
	return s.db.WithContext(ctx).Exec(sql, args...).Error
}
