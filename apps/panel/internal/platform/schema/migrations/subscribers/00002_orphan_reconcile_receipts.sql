-- +goose Up
CREATE SCHEMA IF NOT EXISTS panel;
CREATE TABLE panel.orphan_reconcile_receipts (
    day_bucket bigint NOT NULL,
    subscriber_hash bytea NOT NULL,
    PRIMARY KEY (day_bucket, subscriber_hash)
);
-- +goose Down
DROP TABLE panel.orphan_reconcile_receipts;
