package postgres

import (
	"context"
	"fmt"

	"gorm.io/gorm"
)

// RateLimitRepo keeps fixed one-minute request counters in Postgres so that every API replica sees the
// same numbers (an in-process limiter would multiply the limit by the number of pods). The window is
// computed by the database clock, so replicas with skewed clocks still agree.
type RateLimitRepo struct{ db *gorm.DB }

// Hit counts one request for key in the current minute and returns the number of hits so far,
// including this one.
func (r *RateLimitRepo) Hit(ctx context.Context, key string) (int, error) {
	var hits int
	err := r.db.WithContext(ctx).Raw(`
		INSERT INTO rate_limits (key, window_start, hits) VALUES (?, date_trunc('minute', now()), 1)
		ON CONFLICT (key, window_start) DO UPDATE SET hits = rate_limits.hits + 1
		RETURNING hits`, key).Scan(&hits).Error
	if err != nil {
		return 0, fmt.Errorf("postgres: rate limit: %w", err)
	}
	return hits, nil
}

// DeleteStale removes counters of windows that ended more than an hour ago.
func (r *RateLimitRepo) DeleteStale(ctx context.Context) (int64, error) {
	res := r.db.WithContext(ctx).Exec(`DELETE FROM rate_limits WHERE window_start < now() - interval '1 hour'`)
	if res.Error != nil {
		return 0, fmt.Errorf("postgres: purge rate limits: %w", res.Error)
	}
	return res.RowsAffected, nil
}
