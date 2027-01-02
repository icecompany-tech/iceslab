-- +goose Up
CREATE SCHEMA IF NOT EXISTS panel;

CREATE TABLE panel.ip_check_heads (
    check_name text NOT NULL,
    node_id text NOT NULL,
    address_id text NOT NULL,
    version bigint NOT NULL CHECK (version > 0),
    digest text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (check_name, node_id, address_id)
);

CREATE TABLE panel.ip_check_definitions (
    check_name text NOT NULL,
    node_id text NOT NULL,
    address_id text NOT NULL,
    version bigint NOT NULL CHECK (version > 0),
    digest text NOT NULL,
    schema_version integer NOT NULL CHECK (schema_version = 1),
    mode text NOT NULL,
    source_ip inet NOT NULL,
    expected_public_ip inet,
    route_id text NOT NULL,
    dns_route_id text NOT NULL,
    timeout_nanos bigint NOT NULL CHECK (timeout_nanos > 0),
    ttl_nanos bigint NOT NULL CHECK (ttl_nanos > 0),
    params jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (check_name, node_id, address_id, version),
    UNIQUE (check_name, node_id, address_id, digest)
);

CREATE TABLE panel.ip_check_runs (
    run_id text PRIMARY KEY,
    check_name text NOT NULL,
    node_id text NOT NULL,
    address_id text NOT NULL,
    check_version bigint NOT NULL CHECK (check_version > 0),
    check_digest text NOT NULL,
    status text NOT NULL CHECK (status IN ('pass', 'fail', 'unknown', 'stale')),
    reason text NOT NULL,
    value text NOT NULL,
    observer_id text NOT NULL,
    route_id text NOT NULL,
    source_ip inet NOT NULL,
    observed_public_ip inet NOT NULL,
    observed_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    started_at timestamptz NOT NULL,
    finished_at timestamptz NOT NULL,
    source_generation text NOT NULL,
    source_revision text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY (check_name, node_id, address_id, check_version)
        REFERENCES panel.ip_check_definitions(check_name, node_id, address_id, version)
        ON DELETE RESTRICT
);
CREATE INDEX ip_check_runs_history ON panel.ip_check_runs(check_name, node_id, address_id, created_at DESC, run_id DESC);

-- +goose Down
DROP TABLE panel.ip_check_runs;
DROP TABLE panel.ip_check_definitions;
DROP TABLE panel.ip_check_heads;
