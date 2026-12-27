-- +goose Up
CREATE SCHEMA IF NOT EXISTS panel;
CREATE TABLE panel.node_address_inventory (
    node_id uuid PRIMARY KEY,
    ticket bigint NOT NULL DEFAULT 0,
    expectation_version bigint NOT NULL DEFAULT 0,
    target text NOT NULL,
    generation uuid,
    revision numeric(20,0),
    observed_at timestamptz,
    snapshot jsonb,
    first_confirmed_ips jsonb NOT NULL DEFAULT '{}',
    retired_generations uuid[] NOT NULL DEFAULT '{}',
    failed boolean NOT NULL DEFAULT false,
    needs_new_snapshot boolean NOT NULL DEFAULT false,
    unsupported boolean NOT NULL DEFAULT false
);

CREATE TABLE panel.node_address_expectations (
    node_id uuid NOT NULL,
    address_id uuid NOT NULL,
    expected_ip inet NOT NULL,
    PRIMARY KEY (node_id, address_id),
    CHECK (masklen(expected_ip) = CASE family(expected_ip) WHEN 4 THEN 32 ELSE 128 END)
);

-- +goose Down
DROP TABLE panel.node_address_expectations;
DROP TABLE panel.node_address_inventory;
