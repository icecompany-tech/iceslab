-- +goose Up
CREATE TABLE panel.awg_retired_account_keys (
    key_sha256 bytea PRIMARY KEY CHECK (octet_length(key_sha256) = 32)
);

-- A separate marker distinguishes a private-first install from lost triggers,
-- even when no account key has ever been retired.
CREATE TABLE panel.awg_retired_account_key_hook_state (
    installed boolean PRIMARY KEY CHECK (installed)
);

-- +goose StatementBegin
CREATE FUNCTION panel.awg_account_key_sha256(public_key text) RETURNS bytea
LANGUAGE plpgsql IMMUTABLE STRICT AS $body$
BEGIN
    -- Validate the alphabet, padding bits and length before calling decode.
    -- An invalid historical value must not obstruct account erasure.
    IF octet_length(public_key) <> 44
       OR public_key COLLATE "C" !~ '^[A-Za-z0-9+/]{42}[AEIMQUYcgkosw048]=$'
       OR public_key = 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=' THEN
        RETURN NULL;
    END IF;
    RETURN sha256(decode(public_key, 'base64'));
END;
$body$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION panel.guard_awg_retired_account_key() RETURNS trigger
LANGUAGE plpgsql AS $body$
BEGIN
    IF TG_OP = 'UPDATE' THEN
        IF NEW.amneziawg_public_key IS NOT DISTINCT FROM OLD.amneziawg_public_key THEN
            RETURN NEW;
        END IF;
    END IF;
    IF NOT panel.awg_retired_account_key_hooks_ready(TG_RELID) THEN
        RAISE EXCEPTION 'AWG retired account key hooks are unavailable' USING ERRCODE = '55000';
    END IF;
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END;
$body$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION panel.remember_awg_retired_account_key() RETURNS trigger
LANGUAGE plpgsql AS $body$
DECLARE fingerprint bytea;
BEGIN
    IF TG_OP = 'UPDATE' THEN
        IF NEW.amneziawg_public_key IS NOT DISTINCT FROM OLD.amneziawg_public_key THEN
            RETURN NULL;
        END IF;
    END IF;
    -- If the BEFORE check is lost, this hook alone still refuses the change.
    IF NOT panel.awg_retired_account_key_hooks_ready(TG_RELID) THEN
        RAISE EXCEPTION 'AWG retired account key hooks are unavailable' USING ERRCODE = '55000';
    END IF;
    fingerprint := panel.awg_account_key_sha256(OLD.amneziawg_public_key);
    IF fingerprint IS NOT NULL THEN
        INSERT INTO panel.awg_retired_account_keys(key_sha256) VALUES (fingerprint)
        ON CONFLICT DO NOTHING;
    END IF;
    RETURN NULL;
END;
$body$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION panel.prevent_awg_retired_account_key_reuse() RETURNS trigger
LANGUAGE plpgsql AS $body$
DECLARE users_table regclass := to_regclass('public.users');
BEGIN
    -- Each private hook refuses a reservation if the other is missing.
    -- Check the history only once when both hooks are running.
    IF NOT panel.awg_retired_account_key_hooks_ready(NULL) THEN
        RETURN NULL;
    END IF;
    IF TG_NAME = 'check_awg_retired_account_key_insert_guard' THEN
        RETURN NEW;
    END IF;
    -- Reuse the reservation writer's empty RETURNING contract.
    IF users_table IS NULL
       OR NOT panel.awg_retired_account_key_hooks_ready(users_table)
       OR NOT EXISTS (SELECT FROM panel.awg_retired_account_key_hook_state)
       OR EXISTS (SELECT FROM panel.awg_retired_account_keys
                  WHERE key_sha256 = panel.awg_account_key_sha256(NEW.public_key)) THEN
        RETURN NULL;
    END IF;
    RETURN NEW;
END;
$body$;
-- +goose StatementEnd

CREATE TRIGGER prevent_awg_retired_account_key_reuse
    BEFORE INSERT ON panel.awg_devices
    FOR EACH ROW EXECUTE FUNCTION panel.prevent_awg_retired_account_key_reuse();

CREATE TRIGGER check_awg_retired_account_key_insert_guard
    BEFORE INSERT ON panel.awg_devices
    FOR EACH ROW EXECUTE FUNCTION panel.prevent_awg_retired_account_key_reuse();

-- +goose StatementBegin
CREATE FUNCTION panel.awg_retired_account_key_hooks_ready(users_table regclass) RETURNS boolean
LANGUAGE sql STABLE AS $body$
    -- pg_trigger.tgtype bits: ROW=1, BEFORE=2, INSERT=4, DELETE=8, UPDATE=16.
    -- A NULL users_table checks only the private hook during bootstrap.
    SELECT NOT EXISTS (
        SELECT FROM (VALUES
            ('panel.awg_devices'::regclass, 'prevent_awg_retired_account_key_reuse',
             7, 'panel.prevent_awg_retired_account_key_reuse()'::regprocedure),
            ('panel.awg_devices'::regclass, 'check_awg_retired_account_key_insert_guard',
             7, 'panel.prevent_awg_retired_account_key_reuse()'::regprocedure),
            (users_table, 'iceslab_guard_awg_retired_account_key',
             27, 'panel.guard_awg_retired_account_key()'::regprocedure),
            (users_table, 'iceslab_awg_retired_account_key',
             25, 'panel.remember_awg_retired_account_key()'::regprocedure)
        ) AS expected(rel, name, kind, handler)
        WHERE expected.rel IS NOT NULL AND NOT EXISTS (
            SELECT FROM pg_trigger AS t
            WHERE t.tgrelid = expected.rel AND t.tgname = expected.name
              AND t.tgtype = expected.kind AND t.tgfoid = expected.handler
              AND t.tgenabled IN ('O', 'A') AND NOT t.tgisinternal
              AND t.tgattr::text = '' AND t.tgqual IS NULL AND t.tgnargs = 0
        )
    );
$body$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION panel.install_awg_retired_account_key_hook() RETURNS void
LANGUAGE plpgsql AS $body$
DECLARE users_table regclass;
BEGIN
    PERFORM pg_advisory_xact_lock(17290804, 32);
    IF NOT panel.awg_retired_account_key_hooks_ready(NULL) THEN
        RAISE EXCEPTION 'AWG retired account key insert guard is unavailable' USING ERRCODE = '55000';
    END IF;
    users_table := to_regclass('public.users');
    IF EXISTS (SELECT FROM panel.awg_retired_account_key_hook_state) THEN
        IF users_table IS NULL OR NOT panel.awg_retired_account_key_hooks_ready(users_table) THEN
            RAISE EXCEPTION 'AWG retired account key hooks are unavailable' USING ERRCODE = '55000';
        END IF;
        RETURN;
    END IF;
    IF users_table IS NULL THEN
        RETURN;
    END IF;
    IF EXISTS (SELECT FROM pg_trigger WHERE tgrelid = users_table
               AND tgname IN ('iceslab_guard_awg_retired_account_key', 'iceslab_awg_retired_account_key')) THEN
        RAISE EXCEPTION 'AWG retired account key hook installation is inconsistent' USING ERRCODE = '55000';
    END IF;
    CREATE TRIGGER iceslab_guard_awg_retired_account_key
        BEFORE UPDATE OR DELETE ON public.users
        FOR EACH ROW EXECUTE FUNCTION panel.guard_awg_retired_account_key();
    CREATE TRIGGER iceslab_awg_retired_account_key
        AFTER UPDATE OR DELETE ON public.users
        FOR EACH ROW EXECUTE FUNCTION panel.remember_awg_retired_account_key();
    INSERT INTO panel.awg_retired_account_key_hook_state VALUES (true);
END;
$body$;
-- +goose StatementEnd
SELECT panel.install_awg_retired_account_key_hook();

-- +goose Down
-- +goose StatementBegin
DO $body$
BEGIN
    PERFORM pg_advisory_xact_lock(17290804, 32);
    IF to_regclass('public.users') IS NOT NULL THEN
        LOCK TABLE public.users IN ACCESS EXCLUSIVE MODE NOWAIT;
    END IF;
    LOCK TABLE panel.awg_devices, panel.awg_retired_account_keys IN ACCESS EXCLUSIVE MODE NOWAIT;
    IF EXISTS (SELECT FROM panel.awg_retired_account_keys) THEN
        RAISE EXCEPTION 'cannot discard retired AWG account keys' USING ERRCODE = '55000';
    END IF;
    IF to_regclass('public.users') IS NOT NULL THEN
        DROP TRIGGER IF EXISTS iceslab_guard_awg_retired_account_key ON public.users;
        DROP TRIGGER IF EXISTS iceslab_awg_retired_account_key ON public.users;
    END IF;
END;
$body$;
-- +goose StatementEnd
DROP TRIGGER IF EXISTS check_awg_retired_account_key_insert_guard ON panel.awg_devices;
DROP TRIGGER IF EXISTS prevent_awg_retired_account_key_reuse ON panel.awg_devices;
DROP FUNCTION panel.install_awg_retired_account_key_hook();
DROP FUNCTION panel.awg_retired_account_key_hooks_ready(regclass);
DROP FUNCTION panel.prevent_awg_retired_account_key_reuse();
DROP FUNCTION panel.remember_awg_retired_account_key();
DROP FUNCTION panel.guard_awg_retired_account_key();
DROP FUNCTION panel.awg_account_key_sha256(text);
DROP TABLE panel.awg_retired_account_key_hook_state;
DROP TABLE panel.awg_retired_account_keys;
