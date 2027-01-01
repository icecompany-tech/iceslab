-- +goose Up
-- Native GRE is admitted independently of the public cascade catalog.
-- The current journal proves a node pair, not a dedicated owner's right.
-- An expired intent or a single revocation ACK still occupies BOTH ends.
CREATE VIEW panel.dedicated_native_nodes AS
    SELECT link_id, panel.dedicated_node_uuid(plan->'entry'->>'nodeId') AS node_id
      FROM panel.native_gre_journal WHERE status <> 'revoked'
    UNION ALL
    SELECT link_id, panel.dedicated_node_uuid(plan->'exit'->>'nodeId')
      FROM panel.native_gre_journal WHERE status <> 'revoked';

-- +goose StatementBegin
CREATE FUNCTION panel.guard_dedicated_native() RETURNS trigger
LANGUAGE plpgsql AS $body$
DECLARE
    nodes uuid[];
    target uuid;
BEGIN
    IF TG_TABLE_NAME = 'exit_leases' THEN
        IF NEW.resource_scope <> 'dedicated_node' OR NEW.state = 'released' THEN RETURN NULL; END IF;
        IF TG_OP = 'UPDATE' AND OLD.resource_scope = NEW.resource_scope
           AND OLD.node_id = NEW.node_id AND OLD.state <> 'released' THEN RETURN NULL; END IF;
        target := panel.dedicated_node_uuid(NEW.node_id);
        IF target IS NULL THEN RETURN NULL; END IF;
        nodes := ARRAY[target];
    ELSE
        IF NEW.status = 'revoked' THEN RETURN NULL; END IF;
        -- Progress within an existing claim does not acquire a new node.
        -- Never block shutdown or a retry of a pending withdrawal.
        IF TG_OP = 'UPDATE' AND OLD.status <> 'revoked' AND OLD.plan = NEW.plan THEN RETURN NULL; END IF;
        nodes := ARRAY[panel.dedicated_node_uuid(NEW.plan->'entry'->>'nodeId'),
                       panel.dedicated_node_uuid(NEW.plan->'exit'->>'nodeId')];
        IF array_position(nodes,NULL) IS NOT NULL THEN
            RAISE EXCEPTION 'missing native GRE node identity' USING ERRCODE='23514';
        END IF;
    END IF;
    FOR target IN SELECT DISTINCT id FROM unnest(nodes) n(id) ORDER BY id LOOP
        -- The same gate works before and after public catalogs are installed.
        INSERT INTO panel.dedicated_cascade_gates(scope,id) VALUES ('node',target)
        ON CONFLICT (scope,id) DO UPDATE SET revision=panel.dedicated_cascade_gates.revision+1;
        IF EXISTS (SELECT FROM panel.exit_leases WHERE resource_scope='dedicated_node'
                   AND state <> 'released' AND panel.dedicated_node_uuid(node_id)=target)
          AND EXISTS (SELECT FROM panel.dedicated_native_nodes WHERE node_id=target) THEN
            RAISE EXCEPTION 'dedicated node and native GRE overlap'
              USING ERRCODE='23505', CONSTRAINT='dedicated_node_native_gre_conflict';
        END IF;
    END LOOP;
    RETURN NULL;
END;
$body$;
-- +goose StatementEnd

CREATE TRIGGER iceslab_dedicated_native AFTER INSERT OR UPDATE OF node_id,resource_scope,state
    ON panel.exit_leases FOR EACH ROW EXECUTE FUNCTION panel.guard_dedicated_native();
CREATE TRIGGER iceslab_dedicated_native AFTER INSERT OR UPDATE OF plan,status
    ON panel.native_gre_journal FOR EACH ROW EXECUTE FUNCTION panel.guard_dedicated_native();

-- +goose StatementBegin
DO $body$
BEGIN
    IF EXISTS (SELECT FROM panel.dedicated_native_nodes WHERE node_id IS NULL)
       OR EXISTS (SELECT FROM panel.dedicated_native_nodes n JOIN panel.exit_leases l
                  ON panel.dedicated_node_uuid(l.node_id)=n.node_id
                  WHERE l.resource_scope='dedicated_node' AND l.state <> 'released') THEN
        RAISE EXCEPTION 'resolve ambiguous native GRE claims before migration' USING ERRCODE='55000';
    END IF;
END;
$body$;
-- +goose StatementEnd

-- +goose Down
LOCK TABLE panel.exit_leases, panel.native_gre_journal IN ACCESS EXCLUSIVE MODE NOWAIT;
-- +goose StatementBegin
DO $body$
BEGIN
    IF EXISTS (SELECT FROM panel.exit_leases WHERE resource_scope='dedicated_node' AND state <> 'released') THEN
        RAISE EXCEPTION 'cannot discard the guard for a live dedicated node' USING ERRCODE='55000';
    END IF;
END;
$body$;
-- +goose StatementEnd
DROP TRIGGER iceslab_dedicated_native ON panel.native_gre_journal;
DROP TRIGGER iceslab_dedicated_native ON panel.exit_leases;
DROP FUNCTION panel.guard_dedicated_native();
DROP VIEW panel.dedicated_native_nodes;
