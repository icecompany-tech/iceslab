-- +goose Up
-- A lease is SERIALIZABLE, while operators can edit topology at READ COMMITTED.
-- An advisory lock alone cannot refresh the lease transaction's old snapshot.
-- Both writers change the same row before inspecting the opposite side.
CREATE TABLE panel.dedicated_cascade_gates (
    scope text NOT NULL CHECK (scope IN ('node','cascade')),
    id uuid NOT NULL,
    revision bigint NOT NULL DEFAULT 1,
    PRIMARY KEY (scope,id)
);

-- Older catalogs and test fixtures can also contain opaque node names.
-- Public cascade IDs are UUIDs. Compare all spellings of a UUID by value.
-- +goose StatementBegin
CREATE FUNCTION panel.dedicated_node_uuid(value text) RETURNS uuid
LANGUAGE plpgsql IMMUTABLE STRICT AS $body$
BEGIN
    RETURN value::uuid;
EXCEPTION WHEN invalid_text_representation THEN RETURN NULL;
END;
$body$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION panel.guard_dedicated_cascades() RETURNS trigger
LANGUAGE plpgsql AS $body$
DECLARE
    path_id uuid;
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
        CASE TG_TABLE_NAME
          WHEN 'cascades' THEN path_id := NEW.id;
          WHEN 'cascade_position_nodes' THEN
            SELECT cascade_id INTO STRICT path_id FROM public.cascade_positions
            WHERE id = NEW.position_id FOR SHARE;
            nodes := ARRAY[NEW.node_id];
          WHEN 'cascade_direction_nodes' THEN
            SELECT cascade_id INTO STRICT path_id FROM public.cascade_directions
            WHERE id = NEW.direction_id FOR SHARE;
            nodes := ARRAY[NEW.node_id];
          WHEN 'cascade_hops' THEN
            -- A legacy hop carries credentials for both ends. Re-evaluate
            -- the entire path, including peers without their own config.
            path_id := NEW.cascade_id;
          WHEN 'cascade_links', 'cascade_tunnels' THEN
            path_id := NEW.cascade_id;
            nodes := ARRAY[NEW.from_node_id, NEW.to_node_id];
          ELSE path_id := NEW.cascade_id;
        END CASE;
        -- Serialize enabling a disabled cascade against concurrent membership edits.
        INSERT INTO panel.dedicated_cascade_gates(scope,id) VALUES ('cascade',path_id)
        ON CONFLICT (scope,id) DO UPDATE SET revision = panel.dedicated_cascade_gates.revision + 1;
        IF nodes IS NULL THEN
            SELECT array_agg(DISTINCT node_id) INTO nodes FROM panel.dedicated_cascade_nodes
            WHERE cascade_id = path_id;
        END IF;
    END IF;

    FOR target IN SELECT DISTINCT id FROM unnest(nodes) n(id) ORDER BY id LOOP
        INSERT INTO panel.dedicated_cascade_gates(scope,id) VALUES ('node',target)
        ON CONFLICT (scope,id) DO UPDATE SET revision = panel.dedicated_cascade_gates.revision + 1;
        IF EXISTS (SELECT FROM panel.exit_leases WHERE resource_scope='dedicated_node'
                   AND state <> 'released' AND panel.dedicated_node_uuid(node_id) = target)
           AND EXISTS (SELECT FROM panel.dedicated_cascade_nodes WHERE node_id = target) THEN
            RAISE EXCEPTION 'dedicated node and cascade overlap'
              USING ERRCODE='23505', CONSTRAINT='dedicated_node_cascade_conflict';
        END IF;
    END LOOP;
    RETURN NULL;
END;
$body$;
-- +goose StatementEnd

-- The module schema may be created before the public catalog. Install all
-- cross-catalog hooks together once the latter exists, also on later starts.
-- +goose StatementBegin
CREATE FUNCTION panel.install_dedicated_cascade_hooks() RETURNS void
LANGUAGE plpgsql AS $body$
DECLARE
    hook record;
    changed boolean := false;
BEGIN
    IF to_regclass('public.cascades') IS NULL THEN RETURN; END IF;
    PERFORM pg_advisory_xact_lock(17290804,18);
    IF to_regclass('panel.dedicated_cascade_nodes') IS NULL THEN
        -- Disabled drafts alone do not consume a node. Persisted link or
        -- tunnel material still does, even after the switch flips to off.
        CREATE VIEW panel.dedicated_cascade_nodes AS
          SELECT p.cascade_id,n.node_id FROM public.cascade_positions p
          JOIN public.cascade_position_nodes n ON n.position_id=p.id
          JOIN public.cascades c ON c.id=p.cascade_id WHERE c.enabled
          UNION ALL
          SELECT d.cascade_id,n.node_id FROM public.cascade_directions d
          JOIN public.cascade_direction_nodes n ON n.direction_id=d.id
          JOIN public.cascades c ON c.id=d.cascade_id WHERE c.enabled
          UNION ALL
          SELECT h.cascade_id,h.node_id FROM public.cascade_hops h
          JOIN public.cascades c ON c.id=h.cascade_id
          WHERE c.enabled OR EXISTS (SELECT FROM public.cascade_hops material
             WHERE material.cascade_id=h.cascade_id AND material.link_config IS NOT NULL)
          UNION ALL SELECT cascade_id,from_node_id FROM public.cascade_links
          UNION ALL SELECT cascade_id,to_node_id FROM public.cascade_links
          UNION ALL SELECT cascade_id,from_node_id FROM public.cascade_tunnels
          UNION ALL SELECT cascade_id,to_node_id FROM public.cascade_tunnels;
        changed := true;
    END IF;
    FOR hook IN SELECT * FROM (VALUES
        ('panel.exit_leases','INSERT OR UPDATE OF resource_scope,node_id,state'),
        ('public.cascades','UPDATE OF enabled'),
        ('public.cascade_positions','UPDATE OF cascade_id'),
        ('public.cascade_directions','UPDATE OF cascade_id'),
        ('public.cascade_position_nodes','INSERT OR UPDATE OF node_id,position_id'),
        ('public.cascade_direction_nodes','INSERT OR UPDATE OF node_id,direction_id'),
        ('public.cascade_hops','INSERT OR UPDATE OF node_id,cascade_id,link_config'),
        ('public.cascade_links','INSERT OR UPDATE OF from_node_id,to_node_id,cascade_id'),
        ('public.cascade_tunnels','INSERT OR UPDATE OF from_node_id,to_node_id,cascade_id')
    ) AS hooks(rel,events) LOOP
        IF NOT EXISTS (SELECT FROM pg_trigger WHERE tgrelid=hook.rel::regclass
            AND tgname='iceslab_dedicated_cascade' AND tgenabled IN ('O','A')
            AND tgfoid='panel.guard_dedicated_cascades()'::regprocedure) THEN
            EXECUTE format('CREATE TRIGGER iceslab_dedicated_cascade AFTER %s ON %s FOR EACH ROW EXECUTE FUNCTION panel.guard_dedicated_cascades()',hook.events,hook.rel);
            changed := true;
        END IF;
    END LOOP;
    IF changed AND EXISTS (SELECT FROM panel.exit_leases l JOIN panel.dedicated_cascade_nodes n
                             ON panel.dedicated_node_uuid(l.node_id) = n.node_id
                           WHERE l.resource_scope='dedicated_node' AND l.state <> 'released') THEN
        RAISE EXCEPTION 'resolve existing dedicated node and cascade overlap before migration' USING ERRCODE='55000';
    END IF;
END;
$body$;
-- +goose StatementEnd
SELECT panel.install_dedicated_cascade_hooks();

-- +goose Down
-- +goose StatementBegin
DO $body$
DECLARE rel regclass;
BEGIN
    -- Refuse a concurrent topology write rather than waiting in the
    -- opposite order from a writer inspecting an existing lease.
    FOR rel IN SELECT tgrelid::regclass FROM pg_trigger WHERE tgname='iceslab_dedicated_cascade'
             AND tgfoid='panel.guard_dedicated_cascades()'::regprocedure ORDER BY tgrelid LOOP
        EXECUTE format('LOCK TABLE %s IN ACCESS EXCLUSIVE MODE NOWAIT',rel);
    END LOOP;
    LOCK TABLE panel.exit_leases IN ACCESS EXCLUSIVE MODE NOWAIT;
    IF EXISTS (SELECT FROM panel.exit_leases WHERE resource_scope='dedicated_node' AND state <> 'released') THEN
        RAISE EXCEPTION 'cannot discard the guard for a live dedicated node' USING ERRCODE='55000';
    END IF;
    FOR rel IN SELECT tgrelid::regclass FROM pg_trigger WHERE tgname='iceslab_dedicated_cascade'
             AND tgfoid='panel.guard_dedicated_cascades()'::regprocedure LOOP
        EXECUTE format('DROP TRIGGER iceslab_dedicated_cascade ON %s',rel);
    END LOOP;
END;
$body$;
-- +goose StatementEnd
DROP FUNCTION panel.install_dedicated_cascade_hooks();
DROP FUNCTION panel.guard_dedicated_cascades();
DROP VIEW IF EXISTS panel.dedicated_cascade_nodes;
DROP FUNCTION panel.dedicated_node_uuid(text);
DROP TABLE panel.dedicated_cascade_gates;
