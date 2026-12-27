-- +goose Up
-- The agent fences a user on a binding. An access change can advance the
-- delivery revision without consuming or deleting any device reservation.
CREATE TABLE panel.awg_deliveries (
    binding_id uuid NOT NULL,
    owner_id uuid NOT NULL,
    node_id uuid NOT NULL,
    profile_id uuid NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    phase text NOT NULL CHECK (phase IN ('applying','active','withdrawing','withdrawn')),
    touched_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (binding_id,owner_id)
);

-- +goose Down
DROP TABLE panel.awg_deliveries;
