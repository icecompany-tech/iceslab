-- +goose Up
CREATE TABLE panel.awg_port_reservations (
    id uuid PRIMARY KEY,
    device_id uuid NOT NULL REFERENCES panel.awg_devices(device_id),
    lease_id uuid NOT NULL REFERENCES panel.exit_leases(id),
    exit_node_id uuid NOT NULL,
    public_ip inet NOT NULL,
    local_ip inet NOT NULL,
    transport text NOT NULL CHECK (transport IN ('tcp', 'udp')),
    first_port integer NOT NULL,
    last_port integer NOT NULL,
    peer_first integer NOT NULL,
    proof jsonb NOT NULL CHECK (jsonb_typeof(proof) = 'object'),
    phase text NOT NULL CHECK (phase IN ('reserved', 'applying', 'active', 'withdrawing', 'released')),
    revision bigint NOT NULL CHECK (revision > 0),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    public_port_span int8range GENERATED ALWAYS AS (
        int8range(
            first_port + CASE WHEN transport = 'udp' THEN 65536 ELSE 0 END,
            last_port + 1 + CASE WHEN transport = 'udp' THEN 65536 ELSE 0 END,
            '[)'
        )
    ) STORED,
    CHECK (family(public_ip) = 4 AND masklen(public_ip) = 32),
    CHECK (family(local_ip) = 4 AND masklen(local_ip) = 32),
    CHECK (public_ip <> '0.0.0.0'::inet AND local_ip <> '0.0.0.0'::inet),
    CHECK (first_port BETWEEN 1 AND 65535 AND last_port BETWEEN 1 AND 65535 AND first_port <= last_port),
    CHECK (peer_first BETWEEN 1 AND 65535),
    CHECK (peer_first + (last_port - first_port) <= 65535)
);

-- The transport is encoded into disjoint halves of the range, so this uses
-- only PostgreSQL's built-in inet and range GiST operator classes. TCP and UDP
-- may use the same numeric port, while overlapping ranges of one protocol may
-- not share a public address.
ALTER TABLE panel.awg_port_reservations
    ADD CONSTRAINT awg_port_reservations_public_port_excl
    EXCLUDE USING gist (
        public_ip inet_ops WITH =,
        public_port_span WITH &&
    ) WHERE (phase <> 'released');

-- A local address is scoped to its exit node. These rows are materialized for
-- each live port because uuid/text equality operator classes are not available
-- in core GiST without installing btree_gist.
CREATE TABLE panel.awg_port_reservation_slots (
    reservation_id uuid NOT NULL REFERENCES panel.awg_port_reservations(id) ON DELETE CASCADE,
    exit_node_id uuid NOT NULL,
    local_ip inet NOT NULL,
    transport text NOT NULL CHECK (transport IN ('tcp', 'udp')),
    port integer NOT NULL CHECK (port BETWEEN 1 AND 65535),
    PRIMARY KEY (exit_node_id, local_ip, transport, port),
    UNIQUE (reservation_id, port)
);

-- +goose StatementBegin
CREATE FUNCTION panel.validate_awg_port_reservation() RETURNS trigger
LANGUAGE plpgsql AS $body$
BEGIN
    IF TG_OP = 'INSERT' THEN
        IF NEW.phase <> 'reserved' OR NEW.revision <> 1 THEN
            RAISE EXCEPTION 'AWG port reservation must start reserved at revision 1' USING ERRCODE = '23514';
        END IF;
        PERFORM 1
        FROM panel.exit_leases AS lease
        WHERE lease.id = NEW.lease_id
          AND lease.node_id = NEW.exit_node_id::text
          AND lease.public_ip = NEW.public_ip
          AND lease.protocol = 'amneziawg'
          AND lease.state = 'active'
          AND lease.expires_at > clock_timestamp()
        FOR SHARE;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'AWG port reservation requires an active matching lease' USING ERRCODE = '55000';
        END IF;
        RETURN NEW;
    END IF;

    IF ROW(NEW.id, NEW.device_id, NEW.lease_id, NEW.exit_node_id, NEW.public_ip,
           NEW.local_ip, NEW.transport, NEW.first_port, NEW.last_port, NEW.peer_first,
           NEW.proof, NEW.created_at)
       IS DISTINCT FROM
       ROW(OLD.id, OLD.device_id, OLD.lease_id, OLD.exit_node_id, OLD.public_ip,
           OLD.local_ip, OLD.transport, OLD.first_port, OLD.last_port, OLD.peer_first,
           OLD.proof, OLD.created_at)
    THEN
        RAISE EXCEPTION 'AWG port reservation identity is immutable' USING ERRCODE = '23514';
    END IF;

    IF OLD.phase = 'released' THEN
        RAISE EXCEPTION 'released AWG port reservation cannot be reopened' USING ERRCODE = '23514';
    END IF;
    IF NEW.revision <> OLD.revision + 1 THEN
        RAISE EXCEPTION 'AWG port reservation transition must advance revision once' USING ERRCODE = '23514';
    END IF;

    IF NOT (
        (OLD.phase = 'reserved' AND NEW.phase IN ('applying', 'withdrawing')) OR
        (OLD.phase = 'applying' AND NEW.phase IN ('active', 'withdrawing')) OR
        (OLD.phase = 'active' AND NEW.phase = 'withdrawing') OR
        (OLD.phase = 'withdrawing' AND NEW.phase = 'released')
    ) THEN
        RAISE EXCEPTION 'invalid AWG port reservation phase transition: % -> %', OLD.phase, NEW.phase
            USING ERRCODE = '23514';
    END IF;

    NEW.updated_at := clock_timestamp();
    RETURN NEW;
END;
$body$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION panel.sync_awg_port_reservation_slots() RETURNS trigger
LANGUAGE plpgsql AS $body$
BEGIN
    IF NEW.phase = 'released' THEN
        DELETE FROM panel.awg_port_reservation_slots WHERE reservation_id = NEW.id;
        RETURN NEW;
    END IF;

    IF TG_OP <> 'INSERT' THEN
        RETURN NEW;
    END IF;

    INSERT INTO panel.awg_port_reservation_slots (reservation_id, exit_node_id, local_ip, transport, port)
    SELECT NEW.id, NEW.exit_node_id, NEW.local_ip, NEW.transport, port
    FROM generate_series(NEW.first_port, NEW.last_port) AS generated(port);
    RETURN NEW;
END;
$body$;
-- +goose StatementEnd

CREATE TRIGGER validate_awg_port_reservation
    BEFORE INSERT OR UPDATE ON panel.awg_port_reservations
    FOR EACH ROW EXECUTE FUNCTION panel.validate_awg_port_reservation();

CREATE TRIGGER sync_awg_port_reservation_slots
    AFTER INSERT OR UPDATE ON panel.awg_port_reservations
    FOR EACH ROW EXECUTE FUNCTION panel.sync_awg_port_reservation_slots();

-- Reservations are tombstones. Their history may be removed only by an
-- explicit migration rollback, never by an application statement.
-- +goose StatementBegin
CREATE FUNCTION panel.prevent_awg_port_reservation_delete() RETURNS trigger
LANGUAGE plpgsql AS $body$
BEGIN
    RAISE EXCEPTION 'AWG port reservation history is immutable' USING ERRCODE = '55000';
END;
$body$;
-- +goose StatementEnd

CREATE TRIGGER prevent_awg_port_reservation_delete
    BEFORE DELETE ON panel.awg_port_reservations
    FOR EACH ROW EXECUTE FUNCTION panel.prevent_awg_port_reservation_delete();

-- A lease cannot be released while any of its NAT reservations still holds a
-- port. Cleanup must transition the port to released first.
-- +goose StatementBegin
CREATE FUNCTION panel.prevent_exit_lease_release_with_awg_port() RETURNS trigger
LANGUAGE plpgsql AS $body$
BEGIN
    IF NEW.state = 'released' AND OLD.state <> 'released' AND EXISTS (
        SELECT FROM panel.awg_port_reservations
        WHERE lease_id = NEW.id AND phase <> 'released'
    ) THEN
        RAISE EXCEPTION 'exit lease still has a live AWG port reservation' USING ERRCODE = '55000';
    END IF;
    RETURN NEW;
END;
$body$;
-- +goose StatementEnd

CREATE TRIGGER prevent_exit_lease_release_with_awg_port
    BEFORE UPDATE OF state ON panel.exit_leases
    FOR EACH ROW EXECUTE FUNCTION panel.prevent_exit_lease_release_with_awg_port();

-- A gate write serializes publication on each destination. Unlike a plain
-- advisory lock it also invalidates a competing REPEATABLE READ snapshot.
CREATE INDEX awg_port_live_exit ON panel.awg_port_reservations(exit_node_id) WHERE phase <> 'released';
CREATE TABLE panel.awg_port_gates (
    scope text NOT NULL,
    id uuid NOT NULL,
    revision bigint NOT NULL DEFAULT 1,
    PRIMARY KEY (scope, id)
);

-- +goose StatementBegin
CREATE FUNCTION panel.check_awg_port_node(target uuid) RETURNS void
LANGUAGE plpgsql AS $body$
DECLARE
    occupied integer;
BEGIN
    INSERT INTO panel.awg_port_gates(scope,id) VALUES ('node',target)
    ON CONFLICT (scope,id) DO UPDATE SET revision=panel.awg_port_gates.revision+1;
    IF NOT EXISTS (SELECT FROM panel.awg_port_reservations
                   WHERE exit_node_id=target AND phase <> 'released') THEN
        RETURN;
    END IF;

    WITH hops AS (
        SELECT h.node_id,h.link_config,
               row_number() OVER (PARTITION BY h.cascade_id ORDER BY h.position) AS ord,
               lag(h.link_config) OVER (PARTITION BY h.cascade_id ORDER BY h.position) AS previous
        FROM public.cascade_hops h
        WHERE EXISTS (SELECT FROM public.cascade_hops t
                      WHERE t.node_id=target AND t.cascade_id=h.cascade_id)
    ), links AS (
        SELECT l.port, l.config->>'protocol' AS proto FROM public.cascade_links l WHERE l.to_node_id=target
        UNION ALL SELECT t.port,'hy2' FROM public.cascade_tunnels t WHERE t.to_node_id=target
        UNION ALL SELECT (previous->>'port')::integer,previous->>'protocol'
                  FROM hops WHERE node_id=target AND ord>1
        UNION ALL SELECT (link_config->>'port')::integer,link_config->>'protocol'
                  FROM hops WHERE node_id=target AND ord>1
    ), listeners AS (
        SELECT p.port,CASE WHEN profile.protocol='shadowsocks' THEN 'both' ELSE b.transport::text END AS transport
        FROM public.profile_node_bindings b
        JOIN public.profiles profile ON profile.id=b.profile_id
        LEFT JOIN public.hosts h ON h.binding_id=b.id
        CROSS JOIN LATERAL (VALUES (b.port),(b.public_port),(h.port_override)) AS p(port)
        WHERE b.node_id=target
        UNION ALL
        SELECT port,CASE WHEN proto='shadowsocks' THEN 'both'
                         WHEN proto IN ('hy2','tuic') THEN 'udp' ELSE 'tcp' END FROM links
    )
    SELECT l.port INTO occupied
    FROM listeners l JOIN panel.awg_port_reservations r
      ON l.port BETWEEN r.first_port AND r.last_port AND l.transport IN (r.transport,'both')
    WHERE r.exit_node_id=target AND r.phase <> 'released'
    LIMIT 1;
    IF FOUND THEN
        RAISE EXCEPTION 'AWG reservation conflicts with node listener'
            USING ERRCODE='23505', CONSTRAINT='awg_port_listener_conflict', DETAIL=occupied::text;
    END IF;
END;
$body$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION panel.guard_awg_port_listener() RETURNS trigger
LANGUAGE plpgsql AS $body$
DECLARE
    target uuid;
    paths uuid[];
BEGIN
    CASE TG_TABLE_NAME
        WHEN 'awg_port_reservations' THEN
            PERFORM panel.check_awg_port_node(NEW.exit_node_id);
        WHEN 'profiles' THEN
            IF NEW.protocol IS DISTINCT FROM OLD.protocol THEN
                INSERT INTO panel.awg_port_gates(scope,id) VALUES ('profile',NEW.id)
                ON CONFLICT (scope,id) DO UPDATE SET revision=panel.awg_port_gates.revision+1;
                FOR target IN SELECT DISTINCT node_id FROM public.profile_node_bindings
                              WHERE profile_id=NEW.id ORDER BY node_id LOOP
                    PERFORM panel.check_awg_port_node(target);
                END LOOP;
            END IF;
        WHEN 'profile_node_bindings' THEN
            -- Fence a concurrent change from a single transport to SS2022.
            INSERT INTO panel.awg_port_gates(scope,id) VALUES ('profile',NEW.profile_id)
            ON CONFLICT (scope,id) DO UPDATE SET revision=panel.awg_port_gates.revision+1;
            IF TG_OP='UPDATE' AND OLD.node_id <> NEW.node_id THEN
                PERFORM panel.check_awg_port_node(OLD.node_id);
            END IF;
            PERFORM panel.check_awg_port_node(NEW.node_id);
        WHEN 'hosts' THEN
            IF NEW.port_override IS NOT NULL THEN
                SELECT node_id INTO STRICT target FROM public.profile_node_bindings
                WHERE id=NEW.binding_id FOR SHARE;
                PERFORM panel.check_awg_port_node(target);
            END IF;
        WHEN 'cascade_hops' THEN
            -- Changing a predecessor may change the listener of another node.
            paths := ARRAY[OLD.cascade_id,NEW.cascade_id];
            INSERT INTO panel.awg_port_gates(scope,id)
              SELECT DISTINCT 'cascade',id FROM unnest(paths) p(id) WHERE id IS NOT NULL ORDER BY id
              ON CONFLICT (scope,id) DO UPDATE SET revision=panel.awg_port_gates.revision+1;
            FOR target IN SELECT DISTINCT node_id FROM public.cascade_hops
                          WHERE cascade_id=ANY(paths) ORDER BY node_id LOOP
                PERFORM panel.check_awg_port_node(target);
            END LOOP;
        ELSE
            PERFORM panel.check_awg_port_node(NEW.to_node_id);
    END CASE;
    RETURN NULL;
END;
$body$;
-- +goose StatementEnd

-- The provisioning schema can be bootstrapped before the public catalog.
-- +goose StatementBegin
CREATE FUNCTION panel.install_awg_port_hooks() RETURNS void
LANGUAGE plpgsql AS $body$
DECLARE
    hook record;
BEGIN
    IF to_regclass('public.profile_node_bindings') IS NULL THEN RETURN; END IF;
    PERFORM pg_advisory_xact_lock(17290804,17);
    FOR hook IN SELECT * FROM (VALUES
        ('panel.awg_port_reservations','INSERT'),
        ('public.profiles','UPDATE OF protocol'),
        ('public.profile_node_bindings','INSERT OR UPDATE OF profile_id,node_id,transport,port,public_port'),
        ('public.hosts','INSERT OR UPDATE OF binding_id,port_override'),
        ('public.cascade_links','INSERT OR UPDATE OF to_node_id,port,config'),
        ('public.cascade_tunnels','INSERT OR UPDATE OF to_node_id,port'),
        ('public.cascade_hops','INSERT OR UPDATE OR DELETE')
    ) AS hooks(rel,events) LOOP
        IF NOT EXISTS (SELECT FROM pg_trigger WHERE tgrelid=hook.rel::regclass AND tgname='iceslab_awg_listener') THEN
            EXECUTE format('CREATE TRIGGER iceslab_awg_listener AFTER %s ON %s FOR EACH ROW EXECUTE FUNCTION panel.guard_awg_port_listener()',hook.events,hook.rel);
        END IF;
    END LOOP;
END;
$body$;
-- +goose StatementEnd
SELECT panel.install_awg_port_hooks();

-- +goose Down
LOCK TABLE panel.awg_port_reservations, panel.exit_leases IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $body$
BEGIN
    IF EXISTS (SELECT FROM panel.awg_port_reservations WHERE phase <> 'released') THEN
        RAISE EXCEPTION 'cannot discard live AWG port reservations' USING ERRCODE = '55000';
    END IF;
END;
$body$;
-- +goose StatementEnd

DROP FUNCTION panel.install_awg_port_hooks();
-- Only remove the exact hooks installed by this migration.
-- +goose StatementBegin
DO $body$
DECLARE rel regclass;
BEGIN
    FOR rel IN SELECT tgrelid::regclass FROM pg_trigger
               WHERE tgname='iceslab_awg_listener' AND tgfoid='panel.guard_awg_port_listener()'::regprocedure LOOP
        EXECUTE format('DROP TRIGGER iceslab_awg_listener ON %s', rel);
    END LOOP;
END;
$body$;
-- +goose StatementEnd
DROP FUNCTION panel.guard_awg_port_listener();
DROP FUNCTION panel.check_awg_port_node(uuid);
DROP TABLE panel.awg_port_gates;
DROP TRIGGER prevent_exit_lease_release_with_awg_port ON panel.exit_leases;
DROP FUNCTION panel.prevent_exit_lease_release_with_awg_port();
DROP TRIGGER prevent_awg_port_reservation_delete ON panel.awg_port_reservations;
DROP FUNCTION panel.prevent_awg_port_reservation_delete();
DROP TRIGGER sync_awg_port_reservation_slots ON panel.awg_port_reservations;
DROP TRIGGER validate_awg_port_reservation ON panel.awg_port_reservations;
DROP FUNCTION panel.sync_awg_port_reservation_slots();
DROP FUNCTION panel.validate_awg_port_reservation();
DROP TABLE panel.awg_port_reservation_slots;
DROP TABLE panel.awg_port_reservations;
