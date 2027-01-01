-- +goose Up
-- The first committed writer pins one delivery protocol for the entire
-- binding, including owners without an existing delivery. A unique insert
-- serializes first enrollment against legacy writers even at repeatable read.
LOCK TABLE panel.awg_deliveries IN ACCESS EXCLUSIVE MODE;
CREATE TABLE panel.awg_binding_modes (
    binding_id uuid PRIMARY KEY,
    node_id uuid NOT NULL,
    profile_id uuid NOT NULL,
    leased boolean NOT NULL
);
INSERT INTO panel.awg_binding_modes(binding_id,node_id,profile_id,leased)
SELECT DISTINCT binding_id,node_id,profile_id,false FROM panel.awg_deliveries;

ALTER TABLE panel.awg_deliveries
    ADD COLUMN leased boolean NOT NULL DEFAULT false,
    ADD COLUMN lease_expires_at bigint NOT NULL DEFAULT 0,
    ADD COLUMN lease_attempt bigint NOT NULL DEFAULT 0,
    ADD COLUMN lease_pending_until bigint NOT NULL DEFAULT 0,
    ADD COLUMN lease_digest text NOT NULL DEFAULT '',
    ADD CONSTRAINT awg_delivery_deadline CHECK (
        lease_expires_at >= 0 AND lease_attempt >= 0 AND lease_pending_until >= 0
        AND (lease_digest = '' OR lease_digest ~ '^[0-9a-f]{64}$')
        AND (leased OR (lease_expires_at=0 AND lease_attempt=0 AND lease_pending_until=0 AND lease_digest=''))
        AND (phase='applying' OR lease_pending_until=0)
        AND (NOT leased OR phase<>'active' OR (lease_expires_at>0 AND lease_attempt>0 AND lease_digest<>''))
        AND (phase NOT IN ('withdrawn','withdrawing') OR (lease_expires_at=0 AND lease_digest=''))
    );

-- +goose StatementBegin
CREATE FUNCTION panel.guard_awg_binding_mode() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'AWG binding delivery protocol is immutable' USING ERRCODE='55000';
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER guard_awg_binding_mode BEFORE DELETE OR UPDATE ON panel.awg_binding_modes
    FOR EACH ROW EXECUTE FUNCTION panel.guard_awg_binding_mode();

-- +goose StatementBegin
CREATE FUNCTION panel.guard_awg_delivery_mode() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP='INSERT' AND NOT NEW.leased THEN
        INSERT INTO panel.awg_binding_modes(binding_id,node_id,profile_id,leased)
        VALUES (NEW.binding_id,NEW.node_id,NEW.profile_id,false) ON CONFLICT DO NOTHING;
    END IF;
    IF NOT EXISTS (SELECT FROM panel.awg_binding_modes m
        WHERE m.binding_id=NEW.binding_id AND m.leased=NEW.leased
          AND m.node_id=NEW.node_id AND m.profile_id=NEW.profile_id)
        OR (TG_OP='UPDATE' AND (NEW.binding_id,NEW.owner_id,NEW.leased)
                            IS DISTINCT FROM (OLD.binding_id,OLD.owner_id,OLD.leased)) THEN
        RAISE EXCEPTION 'AWG binding mode mismatch' USING ERRCODE='55000';
    END IF;
    -- Revocation may always request an earlier sweep. A legacy binary
    -- may neither postpone a lease nor acknowledge a v2 withdrawal.
    IF NEW.leased AND current_setting('iceslab.awg_lease_writer',true) IS DISTINCT FROM 'v3' THEN
        IF TG_OP='INSERT' OR NEW.next_check_at>OLD.next_check_at
            OR (OLD.reduction_requested AND NOT NEW.reduction_requested)
            OR (to_jsonb(NEW)-'next_check_at'-'reduction_requested') IS DISTINCT FROM
               (to_jsonb(OLD)-'next_check_at'-'reduction_requested') THEN
            RAISE EXCEPTION 'timed AWG delivery writer required' USING ERRCODE='55000';
        END IF;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER guard_awg_delivery_mode BEFORE INSERT OR UPDATE ON panel.awg_deliveries
    FOR EACH ROW EXECUTE FUNCTION panel.guard_awg_delivery_mode();

-- +goose StatementBegin
CREATE FUNCTION panel.guard_awg_grant_deadline() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT NEW.revoked AND EXISTS (SELECT FROM panel.awg_deliveries d
        WHERE d.binding_id=NEW.binding_id AND d.owner_id=NEW.owner_id AND d.leased
          AND d.lease_expires_at <= extract(epoch FROM clock_timestamp())) THEN
        RAISE EXCEPTION 'expired AWG receipt' USING ERRCODE='40001';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER guard_awg_grant_deadline BEFORE INSERT OR UPDATE ON panel.exit_lease_awg_grants
    FOR EACH ROW EXECUTE FUNCTION panel.guard_awg_grant_deadline();

-- +goose Down
LOCK TABLE panel.awg_deliveries, panel.awg_binding_modes IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT FROM panel.awg_binding_modes WHERE leased) THEN
        RAISE EXCEPTION 'cannot discard AWG lease enrollment' USING ERRCODE='55000';
    END IF;
END;
$$;
-- +goose StatementEnd
DROP TRIGGER guard_awg_grant_deadline ON panel.exit_lease_awg_grants;
DROP FUNCTION panel.guard_awg_grant_deadline();
DROP TRIGGER guard_awg_delivery_mode ON panel.awg_deliveries;
DROP FUNCTION panel.guard_awg_delivery_mode();
DROP TRIGGER guard_awg_binding_mode ON panel.awg_binding_modes;
DROP FUNCTION panel.guard_awg_binding_mode();
ALTER TABLE panel.awg_deliveries DROP CONSTRAINT awg_delivery_deadline,
    DROP COLUMN lease_digest, DROP COLUMN lease_pending_until, DROP COLUMN lease_attempt,
    DROP COLUMN lease_expires_at, DROP COLUMN leased;
DROP TABLE panel.awg_binding_modes;
