-- Modify "rate_limits" table
ALTER TABLE "rate_limits" ALTER COLUMN "window_start" SET DEFAULT date_trunc('minute'::text, now());
