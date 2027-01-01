-- +goose Up
-- Keep the reservation's evidence independent of the node's latest ACK:
-- a replacement daemon may retire its own listeners but cannot inherit
-- application receipts belonging to another process.
CREATE TABLE panel.exit_lease_retirements (
    lease_id uuid PRIMARY KEY REFERENCES panel.exit_leases(id) ON DELETE CASCADE,
    node_id uuid NOT NULL,
    generation uuid NOT NULL CHECK (generation <> '00000000-0000-0000-0000-000000000000'::uuid),
    revision bigint NOT NULL CHECK (revision > 0),
    target text NOT NULL,
    built_at timestamptz NOT NULL
);

-- An agent predating durable daemon retirement can report an empty
-- configuration as successfully applied even after a failed stop.
-- +goose StatementBegin
CREATE FUNCTION panel.guard_dedicated_receipt() RETURNS trigger
LANGUAGE plpgsql AS $body$
DECLARE
    target_node uuid;
    rev bigint;
    stamp timestamptz;
    endpoint text;
    agent uuid;
    observed timestamptz;
    checked_at timestamptz;
BEGIN
    IF NEW.resource_scope <> 'dedicated_node' OR NEW.state = 'released'
        OR to_regclass('public.nodes') IS NULL THEN RETURN NULL; END IF;
    target_node := panel.dedicated_node_uuid(NEW.node_id);
    IF TG_OP = 'UPDATE' AND OLD.state <> 'released' AND OLD.resource_scope = 'dedicated_node'
        AND panel.dedicated_node_uuid(OLD.node_id) IS NOT DISTINCT FROM target_node
        AND NEW.state NOT IN ('applying','active')
        AND (NEW.state IN ('withdrawing','quarantine') OR NEW.expires_at = OLD.expires_at) THEN
        -- Keep withdrawal, pause and quarantine available even if the
        -- node or its proof was lost after reservation.
        RETURN NULL;
    END IF;
    -- Migration 23 checks enabled bindings and revision sync independently.
    -- The original revision backfill also assigned 0/0 to synchronized
    -- nodes. Only a positive revision can prove agent retirement.
    SELECT CASE WHEN n.applied_revision=n.desired_revision AND n.last_inbound_sync_error IS NULL
                    AND n.deleted_at IS NULL THEN n.desired_revision END,
           n.last_inbound_sync_at,n.address INTO rev,stamp,endpoint
      FROM public.nodes n WHERE n.id=target_node FOR SHARE;
    -- Opaque allocator identities may have no corresponding public node.
    -- A lease bound to a real node must remain fenced if that node vanishes.
    IF NOT FOUND AND NOT EXISTS (SELECT FROM panel.exit_lease_retirements WHERE lease_id=NEW.id) THEN
        RETURN NULL;
    END IF;
    -- Membership storage is installed separately after provisioning.
    IF rev > 0 AND to_regclass('panel.inbound_retirements') IS NOT NULL
               AND to_regclass('panel.node_address_inventory') IS NOT NULL THEN
        -- The address census uses a fresh generation on every agent boot.
        -- Retain the inventory lock through the reservation or activation.
        SELECT r.generation, i.observed_at INTO agent, observed
        FROM panel.inbound_retirements r
        JOIN panel.node_address_inventory i ON i.node_id=r.node_id AND i.generation=r.generation
        WHERE r.node_id=target_node AND r.revision=rev AND r.target=endpoint AND r.built_at=stamp
          AND r.generation <> '00000000-0000-0000-0000-000000000000'::uuid
          AND i.target=endpoint AND NOT i.unsupported AND NOT i.failed AND NOT i.needs_new_snapshot
          AND i.snapshot IS NOT NULL AND i.observed_at IS NOT NULL
        FOR SHARE OF i,r;
        IF FOUND THEN
            -- ReserveDedicated checks inventory age and lease TTL after
            -- all resource locks, before committing the initial sale.
            IF TG_OP='INSERT' AND NEW.state='reserved' THEN
                INSERT INTO panel.exit_lease_retirements(lease_id,node_id,generation,revision,target,built_at)
                VALUES (NEW.id,target_node,agent,rev,endpoint,stamp);
                RETURN NULL;
            END IF;
            PERFORM 1 FROM panel.exit_lease_retirements p
              WHERE p.lease_id=NEW.id AND p.node_id=target_node AND p.generation=agent
                AND p.revision=rev AND p.target=endpoint AND p.built_at=stamp FOR SHARE;
            IF FOUND THEN
                -- WHERE is evaluated before row locks are acquired. A wait
                -- on an unchanged row can outlive the inventory deadline.
                checked_at := clock_timestamp();
                -- A renewal (also while paused) cannot revive a lease
                -- whose original deadline passed while waiting.
                IF observed <= checked_at AND observed > checked_at - interval '2 minutes'
                    AND OLD.expires_at > checked_at AND NEW.expires_at > checked_at THEN
                    RETURN NULL;
                END IF;
            END IF;
        END IF;
    END IF;
    RAISE EXCEPTION 'dedicated node has no matching retirement receipt'
        USING ERRCODE='23505', CONSTRAINT='dedicated_node_retirement_required';
END;
$body$;
-- +goose StatementEnd
CREATE TRIGGER iceslab_dedicated_receipt
AFTER INSERT OR UPDATE OF node_id,resource_scope,state,expires_at ON panel.exit_leases
FOR EACH ROW EXECUTE FUNCTION panel.guard_dedicated_receipt();

-- +goose Down
-- +goose StatementBegin
DO $body$
BEGIN
    LOCK TABLE panel.exit_leases IN ACCESS EXCLUSIVE MODE NOWAIT;
    IF EXISTS (SELECT FROM panel.exit_leases WHERE resource_scope='dedicated_node' AND state <> 'released') THEN
        RAISE EXCEPTION 'cannot remove guard for a dedicated node' USING ERRCODE='55000';
    END IF;
    DROP TRIGGER iceslab_dedicated_receipt ON panel.exit_leases;
END;
$body$;
-- +goose StatementEnd
DROP FUNCTION panel.guard_dedicated_receipt();
DROP TABLE panel.exit_lease_retirements;
