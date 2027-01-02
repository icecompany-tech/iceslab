-- +goose Up
CREATE TABLE panel.cutover_reconcile_receipts (
    cutover_id uuid NOT NULL,
    subscriber_hash bytea NOT NULL,
    queued_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (cutover_id, subscriber_hash)
);

-- +goose Down
DROP TABLE panel.cutover_reconcile_receipts;
