-- +goose Up
CREATE INDEX exit_leases_dedicated_due
    ON panel.exit_leases (expires_at, id)
    WHERE resource_scope = 'dedicated_node'
      AND state IN ('reserved', 'applying', 'active', 'paused');

-- +goose Down
DROP INDEX panel.exit_leases_dedicated_due;
