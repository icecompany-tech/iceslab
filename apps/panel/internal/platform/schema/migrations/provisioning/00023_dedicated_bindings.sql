-- +goose Up
-- Current profile bindings have no exclusive owner. Even a hidden host or a
-- disabled profile can be made public without changing the binding. Reserve
-- the node only after the operator has disabled its regular listeners.
-- +goose StatementBegin
CREATE FUNCTION panel.guard_dedicated_bindings() RETURNS trigger
LANGUAGE plpgsql AS $body$
DECLARE target uuid;
    synced boolean;
BEGIN
    IF TG_TABLE_SCHEMA = 'panel' THEN
        IF NEW.resource_scope <> 'dedicated_node' OR NEW.state = 'released' THEN RETURN NULL; END IF;
        target := panel.dedicated_node_uuid(NEW.node_id);
        IF target IS NULL THEN RETURN NULL; END IF;
        -- A successful disable only queues the new drawing. Do not sell a
        -- node while its agent may still be serving the previous revision.
        -- Never prevent cleanup of an existing lease on an unreachable node.
        IF TG_OP = 'INSERT' OR OLD.state = 'released' OR OLD.resource_scope <> 'dedicated_node'
            OR panel.dedicated_node_uuid(OLD.node_id) IS DISTINCT FROM target THEN
            SELECT n.applied_revision = n.desired_revision AND n.last_inbound_sync_error IS NULL
                AND (n.desired_revision = 0 OR n.last_inbound_sync_at IS NOT NULL)
              INTO synced FROM public.nodes n WHERE n.id = target FOR SHARE;
            IF FOUND AND NOT synced THEN
                RAISE EXCEPTION 'dedicated node has an unconfirmed inbound revision'
                  USING ERRCODE='23505', CONSTRAINT='dedicated_node_inbounds_pending';
            END IF;
        END IF;
    ELSE
        IF NOT NEW.enabled THEN RETURN NULL; END IF;
        target := NEW.node_id;
    END IF;
    -- A read or an advisory lock would leave a stale SERIALIZABLE snapshot.
    -- Both writers must touch the same row, including the very first sale.
    INSERT INTO panel.dedicated_cascade_gates(scope,id) VALUES ('node',target)
    ON CONFLICT (scope,id) DO UPDATE SET revision=panel.dedicated_cascade_gates.revision+1;
    IF EXISTS (SELECT FROM panel.exit_leases l WHERE l.resource_scope='dedicated_node'
        AND l.state <> 'released' AND panel.dedicated_node_uuid(l.node_id)=target)
      AND EXISTS (SELECT FROM public.profile_node_bindings b WHERE b.node_id=target AND b.enabled) THEN
        RAISE EXCEPTION 'dedicated node and ordinary binding overlap'
          USING ERRCODE='23505', CONSTRAINT='dedicated_node_binding_conflict';
    END IF;
    RETURN NULL;
END;
$body$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION panel.install_dedicated_binding_hooks() RETURNS void
LANGUAGE plpgsql AS $body$
DECLARE hook record;
    changed boolean := false;
BEGIN
    IF to_regclass('public.profile_node_bindings') IS NULL THEN RETURN; END IF;
    PERFORM pg_advisory_xact_lock(17290804,23);
    FOR hook IN SELECT * FROM (VALUES
        ('panel.exit_leases','node_id,resource_scope,state'),
        ('public.profile_node_bindings','node_id,enabled')
    ) AS hooks(rel,cols) LOOP
        IF NOT EXISTS (SELECT FROM pg_trigger WHERE tgrelid=hook.rel::regclass
            AND tgname='iceslab_dedicated_binding' AND tgenabled IN ('O','A')
            AND tgfoid='panel.guard_dedicated_bindings()'::regprocedure) THEN
            EXECUTE format('CREATE TRIGGER iceslab_dedicated_binding AFTER INSERT OR UPDATE OF %s ON %s FOR EACH ROW EXECUTE FUNCTION panel.guard_dedicated_bindings()',hook.cols,hook.rel);
            changed := true;
        END IF;
    END LOOP;
    IF changed AND EXISTS (SELECT FROM panel.exit_leases l JOIN public.profile_node_bindings b
        ON panel.dedicated_node_uuid(l.node_id)=b.node_id
        WHERE b.enabled AND l.resource_scope='dedicated_node' AND l.state <> 'released') THEN
        RAISE EXCEPTION 'resolve ordinary bindings on dedicated nodes before migration' USING ERRCODE='55000';
    END IF;
END;
$body$;
-- +goose StatementEnd
SELECT panel.install_dedicated_binding_hooks();

-- +goose Down
-- +goose StatementBegin
DO $body$
BEGIN
    LOCK TABLE panel.exit_leases IN ACCESS EXCLUSIVE MODE NOWAIT;
    IF EXISTS (SELECT FROM panel.exit_leases WHERE resource_scope='dedicated_node' AND state <> 'released') THEN
        RAISE EXCEPTION 'cannot remove guard for a dedicated node' USING ERRCODE='55000';
    END IF;
    IF to_regclass('public.profile_node_bindings') IS NOT NULL THEN
        LOCK TABLE public.profile_node_bindings IN ACCESS EXCLUSIVE MODE NOWAIT;
        DROP TRIGGER IF EXISTS iceslab_dedicated_binding ON public.profile_node_bindings;
    END IF;
    DROP TRIGGER IF EXISTS iceslab_dedicated_binding ON panel.exit_leases;
END;
$body$;
-- +goose StatementEnd
DROP FUNCTION panel.install_dedicated_binding_hooks();
DROP FUNCTION panel.guard_dedicated_bindings();
