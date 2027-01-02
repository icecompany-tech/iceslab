-- +goose Up
-- Count observed sequence gaps from this migration forward. Existing streams
-- have no durable information about earlier losses.
ALTER TABLE panel.subscription_journal_streams
    ADD COLUMN skipped_sequences bigint NOT NULL DEFAULT 0
    CHECK (skipped_sequences >= 0 AND skipped_sequences <= last_sequence);

-- +goose Down
ALTER TABLE panel.subscription_journal_streams DROP COLUMN skipped_sequences;
