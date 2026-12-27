-- +goose Up
CREATE TABLE panel.shared_exit_catalog_fence (
    fence_id boolean PRIMARY KEY DEFAULT true CHECK (fence_id),
    touched_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
INSERT INTO panel.shared_exit_catalog_fence (fence_id) VALUES (true);

CREATE TABLE panel.shared_exit_pools (
    pool_id text PRIMARY KEY,
    revision bigint NOT NULL DEFAULT 0 CHECK (revision >= 0),
    next_batch_at timestamptz NOT NULL DEFAULT 'epoch'::timestamptz
);

CREATE TABLE panel.shared_exit_candidates (
    pool_id text NOT NULL REFERENCES panel.shared_exit_pools(pool_id) ON DELETE CASCADE,
    candidate_id text NOT NULL,
    node_id text NOT NULL,
    public_ip inet NOT NULL UNIQUE,
    group_id text NOT NULL,
    weight integer NOT NULL CHECK (weight > 0),
    capacity integer NOT NULL CHECK (capacity > 0),
    soft_limit integer NOT NULL CHECK (soft_limit BETWEEN 1 AND capacity),
    healthy boolean NOT NULL,
    confirmed boolean NOT NULL,
    CHECK (confirmed OR NOT healthy),
    PRIMARY KEY (pool_id, candidate_id)
);

CREATE TABLE panel.shared_exit_assignments (
    pool_id text NOT NULL REFERENCES panel.shared_exit_pools(pool_id) ON DELETE CASCADE,
    user_id text NOT NULL,
    squad_id text NOT NULL,
    product text NOT NULL,
    candidate_id text NOT NULL,
    PRIMARY KEY (pool_id, user_id),
    FOREIGN KEY (pool_id, candidate_id)
        REFERENCES panel.shared_exit_candidates(pool_id, candidate_id)
        ON DELETE CASCADE
);

-- +goose Down
DROP TABLE panel.shared_exit_assignments;
DROP TABLE panel.shared_exit_candidates;
DROP TABLE panel.shared_exit_pools;
DROP TABLE panel.shared_exit_catalog_fence;
