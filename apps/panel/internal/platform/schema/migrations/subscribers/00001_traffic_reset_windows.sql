-- +goose Up
CREATE SCHEMA IF NOT EXISTS panel;
CREATE TABLE panel.traffic_reset_windows (
    strategy text PRIMARY KEY CHECK (strategy IN ('day','week','month','rolling')),
    slot timestamptz NOT NULL,
    last_user_id uuid,
    completed boolean NOT NULL DEFAULT false
);
-- +goose Down
DROP TABLE panel.traffic_reset_windows;
