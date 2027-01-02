-- +goose Up
CREATE TABLE panel.exit_lease_awg_grants (
    device_id uuid PRIMARY KEY,
    owner_id uuid NOT NULL,
    profile_id uuid NOT NULL,
    binding_id uuid NOT NULL,
    entry_node_id uuid NOT NULL,
    exit_node_id uuid NOT NULL,
    product_id uuid NOT NULL,
    lease_id uuid NOT NULL,
    device_revision bigint NOT NULL CHECK (device_revision > 0),
    delivery_revision bigint NOT NULL CHECK (delivery_revision > 0),
    lease_version bigint NOT NULL CHECK (lease_version > 0),
    version bigint NOT NULL CHECK (version > 0),
    revoked boolean NOT NULL,
    CHECK (entry_node_id <> exit_node_id),
    CHECK ('00000000-0000-0000-0000-000000000000'::uuid NOT IN (
        device_id, owner_id, profile_id, binding_id, entry_node_id, exit_node_id, product_id, lease_id
    ))
);

CREATE INDEX exit_lease_awg_grants_active_owner_product
    ON panel.exit_lease_awg_grants (owner_id, product_id) WHERE NOT revoked;

-- +goose StatementBegin
CREATE FUNCTION panel.require_awg_peer_grant_delivery() RETURNS trigger
LANGUAGE plpgsql AS $body$
BEGIN
    IF NEW.revoked THEN
        RETURN NEW;
    END IF;

    -- Grant updates already hold their grant row, while delivery updates
    -- revoke grants in the opposite order. Retry instead of waiting on a
    -- delivery writer that might be waiting for this grant.
    PERFORM 1
    FROM panel.awg_deliveries r
    WHERE r.owner_id = NEW.owner_id
      AND r.profile_id = NEW.profile_id
      AND r.binding_id = NEW.binding_id
      AND r.node_id = NEW.entry_node_id
      AND r.revision = NEW.delivery_revision
      AND r.phase = 'active'
      AND NOT r.reduction_requested
      AND r.applying_device IS NULL
      AND NEW.device_id = ANY(r.confirmed_devices)
    FOR SHARE OF r NOWAIT;

    IF NOT FOUND THEN
        RAISE EXCEPTION 'AWG peer grant requires the current delivery acknowledgement' USING ERRCODE = '40001';
    END IF;
    RETURN NEW;
EXCEPTION
    WHEN lock_not_available THEN
        RAISE EXCEPTION 'AWG peer grant delivery is changing' USING ERRCODE = '40001';
END;
$body$;
-- +goose StatementEnd

CREATE TRIGGER require_awg_peer_grant_delivery
    BEFORE INSERT OR UPDATE ON panel.exit_lease_awg_grants
    FOR EACH ROW EXECUTE FUNCTION panel.require_awg_peer_grant_delivery();

-- +goose StatementBegin
CREATE FUNCTION panel.revoke_awg_peer_grants_after_delivery() RETURNS trigger
LANGUAGE plpgsql AS $body$
BEGIN
    IF NEW.phase = 'applying' THEN
        RETURN NEW;
    END IF;

    UPDATE panel.exit_lease_awg_grants g
    SET revoked = true, version = g.version + 1
    WHERE NOT g.revoked
      AND g.owner_id = NEW.owner_id
      AND g.profile_id = NEW.profile_id
      AND g.binding_id = NEW.binding_id
      AND g.entry_node_id = NEW.node_id
      AND (NEW.phase IN ('withdrawing', 'withdrawn')
           OR (NEW.phase = 'active' AND (g.device_id = ANY(NEW.confirmed_devices)) IS NOT TRUE));
    RETURN NEW;
END;
$body$;
-- +goose StatementEnd

CREATE TRIGGER revoke_awg_peer_grants_after_delivery
    AFTER UPDATE OF phase, confirmed_devices ON panel.awg_deliveries
    FOR EACH ROW EXECUTE FUNCTION panel.revoke_awg_peer_grants_after_delivery();

-- +goose Down
LOCK TABLE panel.awg_deliveries, panel.exit_lease_awg_grants IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $body$
BEGIN
    IF EXISTS (SELECT FROM panel.exit_lease_awg_grants) THEN
        RAISE EXCEPTION 'cannot discard AWG peer grant history' USING ERRCODE = '55000';
    END IF;
END;
$body$;
-- +goose StatementEnd
DROP TRIGGER revoke_awg_peer_grants_after_delivery ON panel.awg_deliveries;
DROP TRIGGER require_awg_peer_grant_delivery ON panel.exit_lease_awg_grants;
DROP FUNCTION panel.revoke_awg_peer_grants_after_delivery();
DROP FUNCTION panel.require_awg_peer_grant_delivery();
DROP TABLE panel.exit_lease_awg_grants;
