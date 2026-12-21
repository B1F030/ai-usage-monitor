-- +goose Up
-- Freeze the best available hint for old readings without rewriting the
-- readings table. Later meter upserts must not relabel earlier observations.
ALTER TABLE quota_meters ADD COLUMN legacy_window_minutes integer;
UPDATE quota_meters SET legacy_window_minutes = window_minutes WHERE window_minutes IS NOT NULL;
ALTER TABLE quota_readings ADD COLUMN window_minutes integer;

-- +goose Down
ALTER TABLE quota_readings DROP COLUMN window_minutes;
ALTER TABLE quota_meters DROP COLUMN legacy_window_minutes;
