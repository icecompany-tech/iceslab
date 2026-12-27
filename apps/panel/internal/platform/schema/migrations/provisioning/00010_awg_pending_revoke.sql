-- +goose Up
-- An applying delivery can include one new device beyond the confirmed set.
-- An explicit revocation must not wait for the abandoned-apply timeout.
ALTER TABLE panel.awg_deliveries
    ADD COLUMN applying_device uuid,
    ADD COLUMN reduction_requested boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE panel.awg_deliveries DROP COLUMN reduction_requested,
    DROP COLUMN applying_device;
