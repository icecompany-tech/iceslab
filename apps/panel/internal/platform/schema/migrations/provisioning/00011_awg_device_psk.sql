-- +goose Up
-- Only a commitment is stored. Existing devices keep the legacy empty value.
ALTER TABLE panel.awg_devices
    ADD COLUMN psk_sha256 text NOT NULL DEFAULT ''
    CHECK (psk_sha256 = '' OR (psk_sha256 ~ '^[0-9a-f]{64}$' AND psk_sha256 <> repeat('0', 64)));

-- Revoked devices retain their commitment just as they retain their public key.
CREATE UNIQUE INDEX awg_device_psk_unique ON panel.awg_devices (psk_sha256)
    WHERE psk_sha256 <> '';

-- Older panel binaries read the old column list. Reject their claims
-- before an agent call for an owner with a protected device. This marker
-- is transaction-local compatibility information, not an authorization
-- credential. Withdrawals and sweep scheduling remain available.
-- +goose StatementBegin
CREATE FUNCTION panel.require_awg_psk_writer() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.phase = 'applying'
       AND (TG_OP = 'INSERT' OR OLD.phase <> 'applying' OR OLD.revision <> NEW.revision)
       AND current_setting('iceslab.awg_psk_writer', true) IS DISTINCT FROM 'v1'
       AND EXISTS (
           SELECT FROM panel.awg_devices d
           WHERE d.owner_id = NEW.owner_id AND d.profile_id = NEW.profile_id
             AND d.psk_sha256 <> ''
             AND (NOT d.revoked OR d.device_id = ANY(NEW.confirmed_devices)
                  OR d.device_id = NEW.applying_device)
       )
    THEN
        RAISE EXCEPTION 'AWG PSK capable delivery writer required' USING ERRCODE = '55000';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER require_awg_psk_writer
    BEFORE INSERT OR UPDATE ON panel.awg_deliveries
    FOR EACH ROW EXECUTE FUNCTION panel.require_awg_psk_writer();

-- +goose Down
-- Never downgrade a provisioned device to PSK-less access.
LOCK TABLE panel.awg_devices IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT FROM panel.awg_devices WHERE psk_sha256 <> '') THEN
        RAISE EXCEPTION 'cannot discard an AWG device PSK requirement';
    END IF;
END;
$$;
-- +goose StatementEnd
DROP TRIGGER require_awg_psk_writer ON panel.awg_deliveries;
DROP FUNCTION panel.require_awg_psk_writer();
ALTER TABLE panel.awg_devices DROP COLUMN psk_sha256;
