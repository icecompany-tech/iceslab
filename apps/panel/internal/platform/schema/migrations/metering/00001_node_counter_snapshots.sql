-- +goose Up
CREATE SCHEMA IF NOT EXISTS panel;
-- One bounded snapshot per reporting node. The observation fences old
-- snapshots after a rollback to a writer that only updates the public cursor.
CREATE TABLE panel.node_counter_snapshots (
    node_id uuid PRIMARY KEY,
    observation_id uuid NOT NULL,
    counters jsonb NOT NULL CHECK (jsonb_typeof(counters) = 'object')
);

-- +goose Down
DROP TABLE panel.node_counter_snapshots;
