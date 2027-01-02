-- +goose Up
CREATE TABLE panel.traffic_calendar_reset_times (
    user_hash bytea PRIMARY KEY,
    applied_at timestamptz NOT NULL
);
CREATE INDEX traffic_calendar_reset_times_applied_at ON panel.traffic_calendar_reset_times (applied_at);

-- +goose Down
DROP TABLE panel.traffic_calendar_reset_times;
