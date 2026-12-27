-- +goose Up
-- An old receipt has no proof of which devices were installed. Leave its
-- allowlist empty so the first sweep fences it instead of guessing its scope.
ALTER TABLE panel.awg_deliveries
    ADD COLUMN confirmed_devices uuid[] NOT NULL DEFAULT '{}'::uuid[],
    ADD COLUMN binding_digest text NOT NULL DEFAULT '',
    ADD COLUMN next_check_at timestamptz NOT NULL DEFAULT now(),
    ADD CONSTRAINT awg_delivery_proof_size CHECK (cardinality(confirmed_devices) <= 256),
    ADD CONSTRAINT awg_delivery_digest CHECK (binding_digest = '' OR binding_digest ~ '^[0-9a-f]{64}$');

CREATE INDEX awg_delivery_due ON panel.awg_deliveries (next_check_at, binding_id, owner_id)
    WHERE phase <> 'withdrawn';

-- +goose Down
DROP INDEX panel.awg_delivery_due;
ALTER TABLE panel.awg_deliveries DROP COLUMN next_check_at,
    DROP COLUMN binding_digest, DROP COLUMN confirmed_devices;
