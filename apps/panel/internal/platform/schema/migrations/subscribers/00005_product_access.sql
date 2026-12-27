-- +goose Up
CREATE SCHEMA IF NOT EXISTS panel;

CREATE TABLE panel.product_access_products (
    product_id uuid PRIMARY KEY,
    version bigint NOT NULL CHECK (version > 0),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE TABLE panel.product_access_bindings (
    binding_id uuid PRIMARY KEY,
    product_id uuid NOT NULL REFERENCES panel.product_access_products(product_id),
    node_id uuid NOT NULL,
    profile_id uuid NOT NULL,
    version bigint NOT NULL CHECK (version > 0),
    active boolean NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX product_access_bindings_product ON panel.product_access_bindings(product_id);

CREATE TABLE panel.product_access_assignments (
    id uuid PRIMARY KEY,
    product_id uuid NOT NULL REFERENCES panel.product_access_products(product_id),
    user_id uuid,
    squad_id uuid,
    version bigint NOT NULL CHECK (version > 0),
    denied boolean NOT NULL,
    revoked boolean NOT NULL,
    lease_id uuid NOT NULL,
    lease_version bigint NOT NULL,
    expires_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CHECK ((user_id IS NOT NULL) <> (squad_id IS NOT NULL)),
    CHECK ((lease_id = '00000000-0000-0000-0000-000000000000' AND lease_version = 0)
        OR (lease_id <> '00000000-0000-0000-0000-000000000000' AND lease_version > 0))
);
CREATE INDEX product_access_assignments_product ON panel.product_access_assignments(product_id);
CREATE INDEX product_access_assignments_user ON panel.product_access_assignments(user_id);
CREATE INDEX product_access_assignments_squad ON panel.product_access_assignments(squad_id);

-- +goose Down
DROP TABLE panel.product_access_assignments;
DROP TABLE panel.product_access_bindings;
DROP TABLE panel.product_access_products;
