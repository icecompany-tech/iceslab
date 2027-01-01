-- +goose Up
-- Opt-in only. A queued redraw is not proof that an old exit stopped
-- serving. Keep the exclusion across removal and allow the same direction
-- to recover its existing member. Never infer a release from a lost row.
CREATE TABLE panel.shared_exit_region_claims (
    node_id uuid PRIMARY KEY,
    region_id uuid NOT NULL,
    cascade_id uuid NOT NULL,
    direction_tag integer NOT NULL CHECK (direction_tag BETWEEN 1 AND 255),
    direction_id uuid NOT NULL,
    conflicted boolean NOT NULL DEFAULT false,
    public_ip inet NOT NULL UNIQUE CHECK (public_ip = host(public_ip)::inet)
);

-- Use the same per-node and per-address write fences as migrations 21/22.
-- A transaction still seeing its old serializable snapshot must abort.
-- +goose StatementBegin
CREATE FUNCTION panel.guard_region_exit_claim() RETURNS trigger
LANGUAGE plpgsql AS $body$
BEGIN
    IF NEW.conflicted OR (TG_OP='UPDATE' AND OLD IS DISTINCT FROM NEW) THEN
        RAISE EXCEPTION 'regional claim identity changed'
            USING ERRCODE='23505',CONSTRAINT='regional_exit_conflict';
    END IF;
    INSERT INTO panel.dedicated_cascade_gates(scope,id) VALUES ('node',NEW.node_id)
    ON CONFLICT (scope,id) DO UPDATE SET revision=panel.dedicated_cascade_gates.revision+1;
    PERFORM panel.fence_exit_ips(ARRAY[NEW.public_ip]);
    IF EXISTS (SELECT FROM panel.exit_leases l WHERE l.state<>'released' AND
               (panel.exit_node_key(l.node_id)=NEW.node_id::text OR host(l.public_ip)::inet=NEW.public_ip))
       OR EXISTS (SELECT FROM panel.shared_exit_candidates c WHERE
                  panel.exit_node_key(c.node_id)=NEW.node_id::text OR host(c.public_ip)::inet=NEW.public_ip)
       OR EXISTS (SELECT FROM panel.exit_lease_address_claims a WHERE a.public_ip=NEW.public_ip) THEN
        RAISE EXCEPTION 'exit already allocated'
            USING ERRCODE='23505',CONSTRAINT='regional_exit_conflict';
    END IF;
    RETURN NULL;
END;
$body$;
-- +goose StatementEnd
CREATE TRIGGER iceslab_regional_claim AFTER INSERT OR UPDATE OF node_id,region_id,cascade_id,direction_id,direction_tag,public_ip ON panel.shared_exit_region_claims
    FOR EACH ROW EXECUTE FUNCTION panel.guard_region_exit_claim();

-- The fleet can discover a new secondary address after a VPS sale.
-- Preserve this fact even if it collides with an older regional claim.
-- Latch the conflict. Losing the next observation must not reopen service.
-- +goose StatementBegin
CREATE FUNCTION panel.quarantine_region_exit() RETURNS trigger
LANGUAGE plpgsql AS $body$
BEGIN
    UPDATE panel.shared_exit_region_claims SET conflicted=true
    WHERE public_ip=host(NEW.public_ip)::inet AND NOT conflicted;
    RETURN NULL;
END;
$body$;
-- +goose StatementEnd
CREATE TRIGGER iceslab_regional_quarantine AFTER INSERT OR UPDATE OF public_ip
    ON panel.exit_lease_address_claims FOR EACH ROW EXECUTE FUNCTION panel.quarantine_region_exit();

-- After the existing node and IP triggers. Do not interfere with an old
-- lease's cleanup, or reject a later inventory observation.
-- +goose StatementBegin
CREATE FUNCTION panel.guard_sale_of_region_exit() RETURNS trigger
LANGUAGE plpgsql AS $body$
DECLARE
    dedicated boolean := false;
BEGIN
    IF TG_TABLE_NAME='exit_leases' THEN
        IF NEW.state='released' THEN RETURN NULL; END IF;
        IF TG_OP='UPDATE' AND OLD.state<>'released' AND
           ROW(OLD.node_id,OLD.public_ip,OLD.resource_scope) IS NOT DISTINCT FROM
           ROW(NEW.node_id,NEW.public_ip,NEW.resource_scope) THEN RETURN NULL; END IF;
        dedicated := NEW.resource_scope='dedicated_node';
    END IF;
    IF EXISTS (SELECT FROM panel.shared_exit_region_claims r
               WHERE r.node_id=panel.dedicated_node_uuid(NEW.node_id)
                  OR r.public_ip=host(NEW.public_ip)::inet) THEN
        RAISE EXCEPTION 'regional exit reserved'
            USING ERRCODE='23505',CONSTRAINT='regional_exit_conflict';
    END IF;
    IF dedicated THEN
        IF EXISTS (SELECT FROM panel.exit_lease_address_claims a
                   JOIN panel.shared_exit_region_claims r USING(public_ip) WHERE a.lease_id=NEW.id) THEN
            RAISE EXCEPTION 'regional exit reserved'
                USING ERRCODE='23505',CONSTRAINT='regional_exit_conflict';
        END IF;
    END IF;
    RETURN NULL;
END;
$body$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER iceslab_regional_sale AFTER INSERT OR UPDATE OF node_id,resource_scope,state,public_ip
    ON panel.exit_leases DEFERRABLE INITIALLY IMMEDIATE FOR EACH ROW EXECUTE FUNCTION panel.guard_sale_of_region_exit();
CREATE TRIGGER iceslab_regional_sale AFTER INSERT OR UPDATE OF node_id,public_ip
    ON panel.shared_exit_candidates FOR EACH ROW EXECUTE FUNCTION panel.guard_sale_of_region_exit();

-- +goose Down
-- +goose StatementBegin
DO $body$
BEGIN
    LOCK TABLE panel.shared_exit_region_claims IN ACCESS EXCLUSIVE MODE NOWAIT;
    IF EXISTS (SELECT FROM panel.shared_exit_region_claims) THEN
        RAISE EXCEPTION 'regional exits still reserved' USING ERRCODE='55000';
    END IF;
END;
$body$;
-- +goose StatementEnd
DROP TRIGGER iceslab_regional_sale ON panel.shared_exit_candidates;
DROP TRIGGER iceslab_regional_sale ON panel.exit_leases;
DROP FUNCTION panel.guard_sale_of_region_exit();
DROP TRIGGER iceslab_regional_claim ON panel.shared_exit_region_claims;
DROP FUNCTION panel.guard_region_exit_claim();
DROP TRIGGER iceslab_regional_quarantine ON panel.exit_lease_address_claims;
DROP FUNCTION panel.quarantine_region_exit();
DROP TABLE panel.shared_exit_region_claims;
