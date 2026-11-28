package postgres

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm/clause"

	"github.com/perryprojects/qdrant-prototype/internal/infra/postgres/model"
	"github.com/perryprojects/qdrant-prototype/internal/infra/postgres/query"
)

// staleWindow is how long a finished counter is kept before DeleteStale removes it.
const staleWindow = time.Hour

// RateLimitRepo keeps fixed one-minute request counters in Postgres so that every API replica sees the
// same numbers (an in-process limiter would multiply the limit by the number of pods). The window is the
// column default, computed by the database clock, so replicas with skewed clocks still agree.
type RateLimitRepo struct{ q *query.Query }

// Hit counts one request for key in the current minute and returns the number of hits so far,
// including this one.
func (r *RateLimitRepo) Hit(ctx context.Context, key string) (int, error) {
	rl := r.q.RateLimit
	row := model.RateLimit{Key: key, Hits: 1} // zero WindowStart: the database fills in the current minute
	err := rl.WithContext(ctx).Clauses(
		clause.OnConflict{
			Columns: []clause.Column{
				{Name: rl.Key.ColumnName().String()},
				{Name: rl.WindowStart.ColumnName().String()},
			},
			DoUpdates: clause.Set{{Column: clause.Column{Name: rl.Hits.ColumnName().String()}, Value: rl.Hits.Add(1)}},
		},
		clause.Returning{Columns: []clause.Column{{Name: rl.Hits.ColumnName().String()}}},
	).Create(&row)
	if err != nil {
		return 0, fmt.Errorf("postgres: rate limit: %w", err)
	}
	return int(row.Hits), nil
}

// DeleteStale removes counters of windows that ended more than an hour ago.
func (r *RateLimitRepo) DeleteStale(ctx context.Context) (int64, error) {
	rl := r.q.RateLimit
	res, err := rl.WithContext(ctx).Where(rl.WindowStart.Lt(time.Now().Add(-staleWindow))).Delete()
	if err != nil {
		return 0, fmt.Errorf("postgres: purge rate limits: %w", err)
	}
	return res.RowsAffected, nil
}
