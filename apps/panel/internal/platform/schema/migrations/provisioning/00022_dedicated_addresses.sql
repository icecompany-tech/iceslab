-- +goose Up
-- A claim denies new sales. It is never evidence for routing or publication.
-- If a real NAT collision appears after a sale, retain both observations and
-- let the operator see the conflict. Do not discard a fleet measurement.
LOCK TABLE panel.exit_leases, panel.shared_exit_candidates IN SHARE MODE NOWAIT;

CREATE TABLE panel.exit_lease_address_claims (
    lease_id uuid NOT NULL REFERENCES panel.exit_leases(id) ON DELETE CASCADE,
    public_ip inet NOT NULL,
    PRIMARY KEY (lease_id, public_ip)
);
CREATE INDEX exit_lease_claim_address ON panel.exit_lease_address_claims(public_ip);

-- Changing the same row forces transactions on older SERIALIZABLE snapshots
-- to abort. A lock alone cannot make a concurrently committed claim visible.
CREATE TABLE panel.exit_lease_ip_fences (
    public_ip inet PRIMARY KEY,
    revision bigint NOT NULL DEFAULT 1
);

-- Conservative exclusion only. Admission still requires the Go inventory
-- checks for eligibility, expected IP, identity, freshness and proof.
-- +goose StatementBegin
CREATE FUNCTION panel.dedicated_observed_ips(doc jsonb) RETURNS inet[]
LANGUAGE sql IMMUTABLE AS $body$
    SELECT ARRAY(
        SELECT DISTINCT (a->'observations'->0->>'publicIp')::inet
        FROM jsonb_array_elements(CASE WHEN jsonb_typeof(doc->'addresses')='array' THEN doc->'addresses' ELSE '[]'::jsonb END) AS entries(a)
        WHERE a->>'kind'='host' AND a->>'up'='true'
          AND CASE WHEN jsonb_typeof(a->'observations')='array' THEN jsonb_array_length(a->'observations')=2 ELSE false END
          AND a->'observations'->0->>'status'='ok'
          AND a->'observations'->1->>'status'='ok'
          AND lower(a->'observations'->0->>'observer') <> lower(a->'observations'->1->>'observer')
          AND a->'observations'->0->>'publicIp'=a->'observations'->1->>'publicIp'
          AND a->'observations'->0->>'publicIp'<>''
        ORDER BY 1
    );
$body$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION panel.fence_exit_ips(ips inet[]) RETURNS void
LANGUAGE sql AS $body$
    INSERT INTO panel.exit_lease_ip_fences(public_ip)
    SELECT DISTINCT addr FROM unnest(ips) AS a(addr) ORDER BY addr
    ON CONFLICT (public_ip) DO UPDATE SET revision=panel.exit_lease_ip_fences.revision+1;
$body$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION panel.guard_dedicated_addresses() RETURNS trigger
LANGUAGE plpgsql AS $body$
DECLARE
    claimant uuid;
    target_node uuid;
    observed inet[];
    ips inet[];
BEGIN
    IF TG_TABLE_NAME='exit_leases' THEN
        IF NEW.state='released' THEN
            IF TG_OP='UPDATE' AND OLD.state<>'released' AND OLD.resource_scope='dedicated_node' THEN
                target_node := panel.dedicated_node_uuid(OLD.node_id);
                IF target_node IS NOT NULL THEN
                    INSERT INTO panel.dedicated_cascade_gates(scope,id) VALUES('node',target_node)
                    ON CONFLICT (scope,id) DO UPDATE SET revision=panel.dedicated_cascade_gates.revision+1;
                END IF;
                DELETE FROM panel.exit_lease_address_claims WHERE lease_id=OLD.id;
            END IF;
            RETURN NULL;
        END IF;
        IF TG_OP='UPDATE' AND OLD.state<>'released' THEN
            IF ROW(NEW.resource_scope,NEW.public_ip,NEW.node_id)
               IS NOT DISTINCT FROM ROW(OLD.resource_scope,OLD.public_ip,OLD.node_id) THEN RETURN NULL; END IF;
            IF OLD.resource_scope='dedicated_node' THEN
                RAISE EXCEPTION 'cannot reassign an unreleased dedicated resource'
                    USING ERRCODE='23514', CONSTRAINT='dedicated_claim_identity';
            END IF;
        END IF;
        IF NEW.resource_scope='dedicated_node' THEN
            claimant := NEW.id;
            target_node := panel.dedicated_node_uuid(NEW.node_id);
            IF target_node IS NOT NULL AND to_regclass('panel.node_address_inventory') IS NOT NULL THEN
                SELECT panel.dedicated_observed_ips(snapshot) INTO observed
                  FROM panel.node_address_inventory WHERE node_id=target_node;
            END IF;
        END IF;
    END IF;
    ips := array_append(observed, host(NEW.public_ip)::inet);
    PERFORM panel.fence_exit_ips(ips);
    IF EXISTS (SELECT FROM panel.exit_lease_address_claims c
               WHERE c.public_ip=ANY(ips) AND c.lease_id IS DISTINCT FROM claimant)
       OR (claimant IS NOT NULL AND (
           EXISTS (SELECT FROM panel.exit_leases l WHERE l.id<>claimant AND l.state<>'released' AND l.public_ip=ANY(ips))
           OR EXISTS (SELECT FROM panel.shared_exit_candidates s WHERE s.public_ip=ANY(ips))
       )) THEN
        RAISE EXCEPTION 'address reserved for another exit'
            USING ERRCODE='23505', CONSTRAINT='dedicated_address_claim_conflict';
    END IF;
    IF claimant IS NOT NULL THEN
        INSERT INTO panel.exit_lease_address_claims(lease_id,public_ip)
        SELECT DISTINCT claimant, value FROM unnest(ips) AS a(value)
        ON CONFLICT DO NOTHING;
    END IF;
    RETURN NULL;
END;
$body$;
-- +goose StatementEnd

-- Order after the per-node gate from migration 21.
CREATE CONSTRAINT TRIGGER iceslab_exit_claim AFTER INSERT OR UPDATE OF node_id,resource_scope,state,public_ip
    ON panel.exit_leases DEFERRABLE INITIALLY IMMEDIATE FOR EACH ROW EXECUTE FUNCTION panel.guard_dedicated_addresses();
CREATE TRIGGER iceslab_exit_claim AFTER INSERT OR UPDATE OF node_id,public_ip
    ON panel.shared_exit_candidates FOR EACH ROW EXECUTE FUNCTION panel.guard_dedicated_addresses();

-- +goose StatementBegin
CREATE FUNCTION panel.keep_dedicated_addresses() RETURNS trigger
LANGUAGE plpgsql AS $body$
DECLARE
    observed inet[];
    claimant uuid;
BEGIN
    observed := panel.dedicated_observed_ips(NEW.snapshot);
    IF cardinality(observed)=0 THEN RETURN NULL; END IF;
    IF TG_OP='UPDATE' AND observed=panel.dedicated_observed_ips(OLD.snapshot) THEN RETURN NULL; END IF;
    INSERT INTO panel.dedicated_cascade_gates(scope,id) VALUES ('node',NEW.node_id)
    ON CONFLICT (scope,id) DO UPDATE SET revision=panel.dedicated_cascade_gates.revision+1;
    SELECT id INTO claimant FROM panel.exit_leases
        WHERE state<>'released' AND resource_scope='dedicated_node'
        AND panel.exit_node_key(node_id)=NEW.node_id::text;
    IF claimant IS NOT NULL THEN
        PERFORM panel.fence_exit_ips(observed);
        INSERT INTO panel.exit_lease_address_claims(lease_id,public_ip)
        SELECT claimant, value FROM unnest(observed) AS a(value) ON CONFLICT DO NOTHING;
    END IF;
    RETURN NULL;
END;
$body$;
-- +goose StatementEnd

-- Protect calls from older writers, including assignment to an existing
-- catalog row after a later observation adds a secondary address.
-- +goose StatementBegin
CREATE FUNCTION panel.guard_shared_assignment_claim() RETURNS trigger
LANGUAGE plpgsql AS $body$
DECLARE
    ip inet;
BEGIN
    SELECT host(c.public_ip)::inet INTO STRICT ip FROM panel.shared_exit_candidates c
        WHERE c.pool_id=NEW.pool_id AND c.candidate_id=NEW.candidate_id FOR SHARE;
    PERFORM panel.fence_exit_ips(ARRAY[ip]);
    IF EXISTS (SELECT FROM panel.exit_lease_address_claims WHERE public_ip=ip) THEN
        RAISE EXCEPTION 'shared address claimed by a dedicated node'
            USING ERRCODE='23505', CONSTRAINT='dedicated_address_claim_conflict';
    END IF;
    RETURN NULL;
END;
$body$;
-- +goose StatementEnd
CREATE TRIGGER iceslab_shared_assignment_claim AFTER INSERT OR UPDATE ON panel.shared_exit_assignments
    FOR EACH ROW EXECUTE FUNCTION panel.guard_shared_assignment_claim();

-- Module order is independent. Install immediately when fleet exists and
-- recheck after all private migrations have run. No writes to fleet rows.
-- +goose StatementBegin
CREATE FUNCTION panel.install_dedicated_address_hooks() RETURNS void
LANGUAGE plpgsql AS $body$
BEGIN
    IF to_regclass('panel.node_address_inventory') IS NULL THEN RETURN; END IF;
    IF EXISTS (SELECT FROM pg_trigger WHERE tgrelid='panel.node_address_inventory'::regclass
               AND tgname='iceslab_inventory_claim' AND tgenabled IN ('O','A')) THEN RETURN; END IF;
    LOCK TABLE panel.node_address_inventory, panel.exit_leases, panel.shared_exit_candidates
        IN SHARE ROW EXCLUSIVE MODE NOWAIT;
    IF EXISTS (SELECT FROM pg_trigger WHERE tgrelid='panel.node_address_inventory'::regclass
               AND tgname='iceslab_inventory_claim' AND tgenabled IN ('O','A')) THEN RETURN; END IF;
    CREATE TRIGGER iceslab_inventory_claim AFTER INSERT OR UPDATE OF snapshot ON panel.node_address_inventory
        FOR EACH ROW EXECUTE FUNCTION panel.keep_dedicated_addresses();

    INSERT INTO panel.exit_lease_address_claims(lease_id, public_ip)
    SELECT l.id, ip.value FROM panel.exit_leases l
    JOIN panel.node_address_inventory i ON i.node_id=panel.dedicated_node_uuid(l.node_id)
    CROSS JOIN LATERAL unnest(panel.dedicated_observed_ips(i.snapshot)) AS ip(value)
    WHERE l.resource_scope='dedicated_node' AND l.state<>'released' ON CONFLICT DO NOTHING;
    IF EXISTS (SELECT FROM panel.exit_lease_address_claims c
               JOIN panel.shared_exit_candidates s USING(public_ip))
       OR EXISTS (SELECT FROM panel.exit_lease_address_claims c
                  JOIN panel.exit_leases l USING(public_ip) WHERE l.id<>c.lease_id AND l.state<>'released')
       OR EXISTS (SELECT FROM panel.exit_lease_address_claims GROUP BY public_ip HAVING count(*)>1) THEN
        RAISE EXCEPTION 'resolve existing dedicated address collisions before upgrade' USING ERRCODE='55000';
    END IF;
END;
$body$;
-- +goose StatementEnd

INSERT INTO panel.exit_lease_address_claims(lease_id,public_ip)
SELECT id,host(public_ip)::inet FROM panel.exit_leases WHERE resource_scope='dedicated_node' AND state<>'released';
-- +goose StatementBegin
DO $body$
BEGIN
    IF EXISTS (SELECT FROM panel.exit_lease_address_claims c JOIN panel.shared_exit_candidates s USING(public_ip)) THEN
        RAISE EXCEPTION 'resolve existing dedicated address collisions before upgrade' USING ERRCODE='55000';
    END IF;
    PERFORM panel.install_dedicated_address_hooks();
END;
$body$;
-- +goose StatementEnd

-- +goose Down
LOCK TABLE panel.exit_leases, panel.shared_exit_candidates IN ACCESS EXCLUSIVE MODE NOWAIT;
-- +goose StatementBegin
DO $body$
BEGIN
    IF EXISTS (SELECT FROM panel.exit_leases WHERE resource_scope='dedicated_node' AND state<>'released') THEN
        RAISE EXCEPTION 'cannot remove active dedicated address claims' USING ERRCODE='55000';
    END IF;
    IF to_regclass('panel.node_address_inventory') IS NOT NULL THEN
        LOCK TABLE panel.node_address_inventory IN ACCESS EXCLUSIVE MODE NOWAIT;
        DROP TRIGGER IF EXISTS iceslab_inventory_claim ON panel.node_address_inventory;
    END IF;
END;
$body$;
-- +goose StatementEnd
DROP TRIGGER iceslab_shared_assignment_claim ON panel.shared_exit_assignments;
DROP FUNCTION panel.guard_shared_assignment_claim();
DROP FUNCTION panel.install_dedicated_address_hooks();
DROP FUNCTION panel.keep_dedicated_addresses();
DROP TRIGGER iceslab_exit_claim ON panel.shared_exit_candidates;
DROP TRIGGER iceslab_exit_claim ON panel.exit_leases;
DROP FUNCTION panel.guard_dedicated_addresses();
DROP FUNCTION panel.fence_exit_ips(inet[]);
DROP FUNCTION panel.dedicated_observed_ips(jsonb);
DROP TABLE panel.exit_lease_address_claims;
DROP TABLE panel.exit_lease_ip_fences;
