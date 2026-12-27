-- +goose Up
CREATE SCHEMA IF NOT EXISTS panel;

CREATE TABLE panel.exit_leases (
    id uuid PRIMARY KEY,
    operation_key text NOT NULL UNIQUE,
    version bigint NOT NULL CHECK (version > 0),
    state text NOT NULL CHECK (state IN ('reserved','applying','active','paused','withdrawing','quarantine','released')),
    user_id text NOT NULL,
    squad_id text NOT NULL DEFAULT '',
    pool_id text NOT NULL,
    product text NOT NULL,
    protocol text NOT NULL DEFAULT '',
    candidate_id text NOT NULL,
    node_id text NOT NULL,
    public_ip inet NOT NULL,
    external_ip inet,
    expires_at timestamptz NOT NULL,
    ttl_nanos bigint NOT NULL CHECK (ttl_nanos > 0),
    quarantine_until timestamptz,
    quarantine_nanos bigint NOT NULL CHECK (quarantine_nanos > 0),
    request_digest text NOT NULL,
    resource_scope text NOT NULL,
    owner_id text NOT NULL DEFAULT '',
    group_id text NOT NULL DEFAULT '',
    candidate_weight integer NOT NULL CHECK (candidate_weight > 0),
    candidate_capacity integer NOT NULL CHECK (candidate_capacity > 0),
    candidate_healthy boolean NOT NULL,
    candidate_confirmed boolean NOT NULL,
    candidate_state text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE UNIQUE INDEX exit_leases_live_public_ip
    ON panel.exit_leases (public_ip)
    WHERE state <> 'released';

CREATE TABLE panel.exit_lease_receipts (
    lease_id uuid NOT NULL REFERENCES panel.exit_leases(id) ON DELETE CASCADE,
    side text NOT NULL CHECK (side IN ('entry','exit')),
    version bigint NOT NULL CHECK (version > 0),
    public_ip inet NOT NULL,
    applied_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (lease_id, side)
);

CREATE TABLE panel.exit_lease_cleanups (
    lease_id uuid NOT NULL REFERENCES panel.exit_leases(id) ON DELETE CASCADE,
    side text NOT NULL CHECK (side IN ('entry','exit')),
    version bigint NOT NULL CHECK (version > 0),
    public_ip inet NOT NULL,
    sessions_closed boolean NOT NULL,
    forwards_closed boolean NOT NULL,
    cleaned_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (lease_id, side)
);

CREATE TABLE panel.exit_lease_node_locks (
    node_id text NOT NULL,
    lease_id uuid NOT NULL REFERENCES panel.exit_leases(id) ON DELETE CASCADE,
    dedicated boolean NOT NULL,
    PRIMARY KEY (node_id, lease_id)
);
CREATE INDEX exit_lease_node_locks_node ON panel.exit_lease_node_locks (node_id);

-- +goose Down
DROP TABLE panel.exit_lease_node_locks;
DROP TABLE panel.exit_lease_cleanups;
DROP TABLE panel.exit_lease_receipts;
DROP INDEX panel.exit_leases_live_public_ip;
DROP TABLE panel.exit_leases;
