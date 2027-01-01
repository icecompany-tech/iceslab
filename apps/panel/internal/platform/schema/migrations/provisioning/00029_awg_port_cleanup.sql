-- +goose Up
-- An application must leave a durable identity before a command can escape.
-- Existing sent rows without one stay quarantined, never backfill evidence.
ALTER TABLE panel.awg_port_reservations
    ADD COLUMN installation_id uuid UNIQUE,
    ADD COLUMN exit_generation uuid,
    ADD COLUMN route_sha256 text,
    ADD COLUMN cleanup_id uuid UNIQUE,
    ADD COLUMN cleanup_intent bytea;

-- Enroll an independently verified exit leaf before dispatch. A leaf
-- cannot represent another exit. A new generation requires enrollment.
CREATE TABLE panel.awg_port_exit_pins (
    node_id uuid NOT NULL CHECK (node_id <> '00000000-0000-0000-0000-000000000000'),
    generation uuid NOT NULL CHECK (generation <> '00000000-0000-0000-0000-000000000000'),
    leaf_sha256 bytea NOT NULL UNIQUE CHECK (octet_length(leaf_sha256)=32 AND leaf_sha256 <> decode(repeat('00',32),'hex')),
    PRIMARY KEY(node_id,generation)
);

-- +goose StatementBegin
CREATE FUNCTION panel.guard_awg_port_pin() RETURNS trigger LANGUAGE plpgsql AS $body$
BEGIN
    RAISE EXCEPTION 'immutable AWG exit identity' USING ERRCODE='55000';
END;
$body$;
-- +goose StatementEnd
CREATE TRIGGER guard_awg_port_pin BEFORE UPDATE OR DELETE ON panel.awg_port_exit_pins
    FOR EACH ROW EXECUTE FUNCTION panel.guard_awg_port_pin();

ALTER TABLE panel.awg_port_reservations ADD CONSTRAINT awg_port_enrolled_exit
    FOREIGN KEY(exit_node_id,exit_generation) REFERENCES panel.awg_port_exit_pins(node_id,generation);

CREATE TABLE panel.awg_port_anchors (
    installation_id uuid PRIMARY KEY REFERENCES panel.awg_port_reservations(installation_id),
    intent bytea NOT NULL CHECK (octet_length(intent)=32 AND intent <> decode(repeat('00',32),'hex')),
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

-- The agent allocates its cleanup ticket and syncs the record before
-- deleting the rules. The receipt is an independent, insert-only record.
CREATE TABLE panel.awg_port_cleanup_receipts (
    installation_id uuid PRIMARY KEY REFERENCES panel.awg_port_anchors(installation_id),
    withdrawal bigint NOT NULL CHECK (withdrawal IN (3,4)),
    cleanup_id uuid NOT NULL UNIQUE CHECK (cleanup_id<>'00000000-0000-0000-0000-000000000000'::uuid),
    intent bytea NOT NULL,
    record_sha256 bytea NOT NULL CHECK (record_sha256=sha256(intent || uuid_send(cleanup_id))),
    confirmed_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

-- +goose StatementBegin
CREATE FUNCTION panel.commit_awg_port_cleanup() RETURNS trigger LANGUAGE plpgsql AS $body$
BEGIN
    IF TG_OP <> 'INSERT' THEN
        RAISE EXCEPTION 'immutable AWG port receipt' USING ERRCODE='55000';
    END IF;
    UPDATE panel.awg_port_reservations SET phase='released', revision=revision+1,
        cleanup_id=NEW.cleanup_id, cleanup_intent=NEW.intent
    WHERE installation_id=NEW.installation_id AND phase='withdrawing' AND revision=NEW.withdrawal;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'AWG port withdrawal not pending' USING ERRCODE='55000';
    END IF;
    RETURN NEW;
END;
$body$;
-- +goose StatementEnd
CREATE TRIGGER commit_awg_port_cleanup AFTER INSERT OR UPDATE OR DELETE ON panel.awg_port_cleanup_receipts
    FOR EACH ROW EXECUTE FUNCTION panel.commit_awg_port_cleanup();

-- +goose StatementBegin
CREATE FUNCTION panel.guard_awg_port_anchor() RETURNS trigger LANGUAGE plpgsql AS $body$
BEGIN
    IF TG_OP <> 'INSERT' THEN
        RAISE EXCEPTION 'immutable AWG port anchor' USING ERRCODE='55000';
    END IF;
    PERFORM 1 FROM panel.awg_port_reservations
    WHERE installation_id=NEW.installation_id
      AND ((phase='applying' AND revision=2) OR (phase='withdrawing' AND revision=3))
    FOR UPDATE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'AWG port no longer applying' USING ERRCODE='55000';
    END IF;
    RETURN NEW;
END;
$body$;
-- +goose StatementEnd
CREATE TRIGGER guard_awg_port_anchor BEFORE INSERT OR UPDATE OR DELETE ON panel.awg_port_anchors
    FOR EACH ROW EXECUTE FUNCTION panel.guard_awg_port_anchor();

-- +goose StatementBegin
CREATE FUNCTION panel.guard_awg_port_dispatch() RETURNS trigger LANGUAGE plpgsql AS $body$
BEGIN
    IF TG_OP='INSERT' THEN
        IF num_nonnulls(NEW.installation_id,NEW.exit_generation,NEW.route_sha256,NEW.cleanup_id,NEW.cleanup_intent)<>0 THEN
            RAISE EXCEPTION 'prepopulated AWG port evidence' USING ERRCODE='23514';
        END IF;
        RETURN NEW;
    END IF;
    IF OLD.phase='reserved' AND NEW.phase='applying' THEN
        IF NEW.installation_id IS NULL OR NEW.installation_id='00000000-0000-0000-0000-000000000000'::uuid
           OR NEW.exit_generation IS NULL OR NEW.exit_generation='00000000-0000-0000-0000-000000000000'::uuid
           OR NEW.route_sha256 IS NULL OR NEW.route_sha256 !~ '^[0-9a-f]{64}$'
           OR NOT EXISTS (SELECT 1 FROM panel.native_gre_journal j
               WHERE j.link_id::text=OLD.proof#>>'{Proof,LinkID}' AND j.status='active'
                 AND j.revision::text=OLD.proof#>>'{Request,RouteRevision}'
                 AND j.plan->>'attemptId'=OLD.proof#>>'{Request,AttemptID}'
                 AND j.plan_sha256=NEW.route_sha256
                 AND j.plan#>>'{exit,nodeId}'=OLD.exit_node_id::text
                 AND j.plan#>>'{exit,generation}'=NEW.exit_generation::text
                 AND j.valid_until>clock_timestamp()+interval '500 milliseconds') THEN
            RAISE EXCEPTION 'unverified AWG port installation' USING ERRCODE='55000';
        END IF;
    ELSIF ROW(NEW.installation_id,NEW.exit_generation,NEW.route_sha256)
        IS DISTINCT FROM ROW(OLD.installation_id,OLD.exit_generation,OLD.route_sha256) THEN
        RAISE EXCEPTION 'immutable AWG port installation' USING ERRCODE='23514';
    END IF;
    IF NEW.phase='active' AND NOT EXISTS (
        SELECT FROM panel.awg_port_anchors WHERE installation_id=OLD.installation_id
    ) THEN
        RAISE EXCEPTION 'missing AWG port anchor' USING ERRCODE='55000';
    END IF;
    IF OLD.phase='withdrawing' AND OLD.revision>2 AND NEW.phase='released' THEN
        IF NEW.cleanup_id IS NULL OR NEW.cleanup_id='00000000-0000-0000-0000-000000000000'::uuid
           OR NOT EXISTS (SELECT FROM panel.awg_port_anchors a
               JOIN panel.awg_port_cleanup_receipts c USING (installation_id)
               WHERE a.installation_id=OLD.installation_id AND a.intent=NEW.cleanup_intent
                 AND c.intent=a.intent AND c.cleanup_id=NEW.cleanup_id AND c.withdrawal=OLD.revision) THEN
            RAISE EXCEPTION 'AWG port cleanup receipt required'
                USING ERRCODE='55000', CONSTRAINT='awg_port_cleanup_required';
        END IF;
    ELSIF NEW.cleanup_id IS NOT NULL OR NEW.cleanup_intent IS NOT NULL THEN
        RAISE EXCEPTION 'premature AWG port cleanup' USING ERRCODE='23514';
    END IF;
    RETURN NEW;
END;
$body$;
-- +goose StatementEnd
CREATE TRIGGER guard_awg_port_dispatch BEFORE INSERT OR UPDATE ON panel.awg_port_reservations
    FOR EACH ROW EXECUTE FUNCTION panel.guard_awg_port_dispatch();

-- +goose Down
-- +goose StatementBegin
DO $body$
BEGIN
    LOCK TABLE panel.awg_port_reservations IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT FROM panel.awg_port_reservations WHERE installation_id IS NOT NULL) THEN
        RAISE EXCEPTION 'cannot discard AWG port evidence' USING ERRCODE='55000';
    END IF;
END;
$body$;
-- +goose StatementEnd
DROP TRIGGER guard_awg_port_dispatch ON panel.awg_port_reservations;
DROP FUNCTION panel.guard_awg_port_dispatch();
DROP TABLE panel.awg_port_cleanup_receipts;
DROP FUNCTION panel.commit_awg_port_cleanup();
DROP TABLE panel.awg_port_anchors;
DROP FUNCTION panel.guard_awg_port_anchor();
ALTER TABLE panel.awg_port_reservations DROP CONSTRAINT awg_port_enrolled_exit;
DROP TABLE panel.awg_port_exit_pins;
DROP FUNCTION panel.guard_awg_port_pin();
ALTER TABLE panel.awg_port_reservations DROP COLUMN installation_id, DROP COLUMN exit_generation,
    DROP COLUMN route_sha256, DROP COLUMN cleanup_id, DROP COLUMN cleanup_intent;
