-- +goose Up
CREATE SCHEMA IF NOT EXISTS panel;
CREATE TABLE panel.subscription_journal_streams (
    stream_id uuid PRIMARY KEY,
    last_sequence bigint NOT NULL CHECK (last_sequence >= 0)
);

-- +goose Down
DROP TABLE panel.subscription_journal_streams;
