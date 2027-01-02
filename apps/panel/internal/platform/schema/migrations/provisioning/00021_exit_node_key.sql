-- +goose Up
-- Normalize only the resource key. Access, operation replay and the original
-- lease-to-lock join still compare the exact identity supplied by the caller.
CREATE FUNCTION panel.exit_node_key(value text) RETURNS text
LANGUAGE sql IMMUTABLE STRICT AS 'SELECT COALESCE(panel.dedicated_node_uuid($1)::text, $1)';

LOCK TABLE panel.exit_leases, panel.shared_exit_candidates, panel.exit_lease_node_locks IN SHARE MODE NOWAIT;
CREATE INDEX exit_lease_node_key ON panel.exit_lease_node_locks (panel.exit_node_key(node_id));
CREATE INDEX shared_exit_node_key ON panel.shared_exit_candidates (panel.exit_node_key(node_id));
CREATE INDEX dedicated_exit_node_key ON panel.exit_leases (panel.exit_node_key(node_id))
    WHERE state <> 'released';

-- +goose StatementBegin
DO $body$
BEGIN
    IF EXISTS (
        SELECT FROM panel.exit_leases d
        WHERE d.resource_scope = 'dedicated_node' AND d.state <> 'released'
        AND (EXISTS (
            SELECT FROM panel.exit_leases l WHERE l.id <> d.id AND l.state <> 'released'
            AND panel.exit_node_key(l.node_id) = panel.exit_node_key(d.node_id)
        ) OR EXISTS (
            SELECT FROM panel.shared_exit_candidates s
            WHERE panel.exit_node_key(s.node_id) = panel.exit_node_key(d.node_id)
        ))
    ) THEN
        RAISE EXCEPTION 'resolve competing dedicated node claims before upgrade' USING ERRCODE='55000';
    END IF;
END;
$body$;
-- +goose StatementEnd

-- Older application processes still compare node_id as plain text.
-- Touch the same per-node gate as cascade and native GRE admission, even
-- for shared and personal writers, to fence stale SERIALIZABLE snapshots.
-- +goose StatementBegin
CREATE FUNCTION panel.guard_dedicated_exit() RETURNS trigger
LANGUAGE plpgsql AS $body$
DECLARE
    target uuid;
BEGIN
    IF TG_TABLE_NAME = 'exit_leases' THEN
        IF NEW.state = 'released' THEN RETURN NULL; END IF;
        IF TG_OP = 'UPDATE' AND OLD.node_id = NEW.node_id
           AND OLD.state <> 'released' AND OLD.resource_scope = NEW.resource_scope THEN
            RETURN NULL;
        END IF;
    END IF;
    target := panel.dedicated_node_uuid(NEW.node_id);
    IF target IS NULL THEN RETURN NULL; END IF;
    INSERT INTO panel.dedicated_cascade_gates(scope,id) VALUES ('node',target)
    ON CONFLICT (scope,id) DO UPDATE SET revision=panel.dedicated_cascade_gates.revision+1;

    IF EXISTS (
        SELECT FROM panel.exit_leases d
        WHERE d.resource_scope='dedicated_node' AND d.state <> 'released'
          AND panel.exit_node_key(d.node_id)=target::text
          AND (EXISTS (SELECT FROM panel.exit_leases l WHERE l.id <> d.id AND l.state <> 'released'
                       AND panel.exit_node_key(l.node_id)=target::text)
            OR EXISTS (SELECT FROM panel.shared_exit_candidates s
                       WHERE panel.exit_node_key(s.node_id)=target::text))
    ) THEN
        RAISE EXCEPTION 'dedicated node already claimed'
            USING ERRCODE='23505', CONSTRAINT='dedicated_node_exit_conflict';
    END IF;
    RETURN NULL;
END;
$body$;
-- +goose StatementEnd

CREATE TRIGGER iceslab_dedicated_exit AFTER INSERT OR UPDATE OF node_id,resource_scope,state
    ON panel.exit_leases FOR EACH ROW EXECUTE FUNCTION panel.guard_dedicated_exit();
CREATE TRIGGER iceslab_dedicated_exit AFTER INSERT OR UPDATE OF node_id
    ON panel.shared_exit_candidates FOR EACH ROW EXECUTE FUNCTION panel.guard_dedicated_exit();

-- +goose Down
LOCK TABLE panel.exit_leases, panel.shared_exit_candidates, panel.exit_lease_node_locks IN ACCESS EXCLUSIVE MODE NOWAIT;
-- +goose StatementBegin
DO $body$
BEGIN
    IF EXISTS (SELECT FROM panel.exit_leases WHERE resource_scope = 'dedicated_node' AND state <> 'released') THEN
        RAISE EXCEPTION 'cannot remove identity protection for a live dedicated node' USING ERRCODE='55000';
    END IF;
END;
$body$;
-- +goose StatementEnd
DROP TRIGGER iceslab_dedicated_exit ON panel.shared_exit_candidates;
DROP TRIGGER iceslab_dedicated_exit ON panel.exit_leases;
DROP FUNCTION panel.guard_dedicated_exit();
DROP INDEX panel.dedicated_exit_node_key;
DROP INDEX panel.shared_exit_node_key;
DROP INDEX panel.exit_lease_node_key;
DROP FUNCTION panel.exit_node_key(text);
