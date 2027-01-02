-- +goose Up
CREATE TABLE panel.product_access_personal_receipts (
    user_id uuid NOT NULL,
    node_id uuid NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    active boolean NOT NULL,
    pending boolean NOT NULL,
    invalidated boolean NOT NULL DEFAULT false,
    assignment_id uuid NOT NULL,
    binding_id uuid NOT NULL,
    lease_id uuid NOT NULL,
    xray_uuid uuid NOT NULL,
    address_id uuid NOT NULL,
    assignment_version bigint NOT NULL,
    binding_version bigint NOT NULL,
    lease_version bigint NOT NULL,
    expires_at bigint NOT NULL,
    CHECK (
        (active AND assignment_version > 0 AND binding_version > 0 AND lease_version > 0 AND expires_at > 0)
        OR (NOT active AND NOT pending AND assignment_version = 0 AND binding_version = 0 AND lease_version = 0 AND expires_at = 0)
    ),
    CHECK (NOT invalidated OR (active AND pending)),
    PRIMARY KEY (user_id, node_id)
);

-- +goose Down
DROP TABLE panel.product_access_personal_receipts;
