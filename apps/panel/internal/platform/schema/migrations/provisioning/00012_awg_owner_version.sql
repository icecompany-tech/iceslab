-- +goose Up
-- This is an account generation, not a Telegram directory. Never store the
-- external ID here. Creation starts at 1. A removal also fences UUID reuse.
CREATE TABLE panel.awg_owner_epochs (
    owner_id uuid PRIMARY KEY,
    version bigint NOT NULL CHECK (version > 1)
);

-- Existing credentials have no evidence tying them to today's account.
-- Retain their IDs, addresses and keys, but never publish them again.
ALTER TABLE panel.awg_devices ADD COLUMN owner_version bigint NOT NULL DEFAULT 0
    CHECK (owner_version >= 0);
ALTER TABLE panel.awg_devices ALTER COLUMN owner_version DROP DEFAULT;

-- +goose StatementBegin
CREATE FUNCTION panel.bump_awg_owner_epoch() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' OR NEW.telegram_id IS DISTINCT FROM OLD.telegram_id
       OR NEW.id IS DISTINCT FROM OLD.id THEN
        INSERT INTO panel.awg_owner_epochs(owner_id,version) VALUES(OLD.id,2)
        ON CONFLICT(owner_id) DO UPDATE SET version = panel.awg_owner_epochs.version + 1;
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

-- Up can also run on a private-only database before public bootstrap.
-- Install the hook when users exists, under the installation lock. Do not
-- take delivery or device locks from the account writer.
-- +goose StatementBegin
CREATE FUNCTION panel.install_awg_owner_hook() RETURNS void
LANGUAGE plpgsql AS $$
BEGIN
    IF to_regclass('public.users') IS NULL THEN RETURN; END IF;
    PERFORM pg_advisory_xact_lock(17290804, 14);
    IF NOT EXISTS (SELECT FROM pg_trigger WHERE tgrelid='public.users'::regclass
                   AND tgname='iceslab_awg_owner_epoch') THEN
        IF EXISTS (SELECT FROM panel.awg_devices WHERE owner_version > 0) THEN
            RAISE EXCEPTION 'AWG owner history needs verification';
        END IF;
        CREATE TRIGGER iceslab_awg_owner_epoch
            AFTER UPDATE OF telegram_id,id OR DELETE ON public.users
            FOR EACH ROW EXECUTE FUNCTION panel.bump_awg_owner_epoch();
    END IF;
END;
$$;
-- +goose StatementEnd
SELECT panel.install_awg_owner_hook();

-- +goose StatementBegin
CREATE FUNCTION panel.awg_owner_version(account uuid) RETURNS bigint
LANGUAGE sql STABLE AS $$
    SELECT COALESCE((SELECT version FROM panel.awg_owner_epochs WHERE owner_id=account),1::bigint)
    WHERE EXISTS (SELECT FROM pg_trigger WHERE tgrelid=to_regclass('public.users')
                  AND tgname='iceslab_awg_owner_epoch' AND tgenabled IN ('O','A')
                  AND tgfoid='panel.bump_awg_owner_epoch()'::regprocedure);
$$;
-- +goose StatementEnd

-- Old binaries can still withdraw, but cannot claim or acknowledge grants.
-- +goose StatementBegin
CREATE FUNCTION panel.require_awg_owner_writer() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF ((NEW.phase='applying' AND (TG_OP='INSERT' OR OLD.phase<>'applying' OR OLD.revision<>NEW.revision))
        OR (NEW.phase='active' AND TG_OP='UPDATE' AND OLD.phase='applying')
        -- An older worker must not claim and repeatedly postpone a sweep
        -- it cannot evaluate. Immediate scheduling and withdrawal stay open.
        OR (TG_OP='UPDATE' AND NEW.phase IN ('active','applying')
            AND NEW.next_check_at > OLD.next_check_at))
        AND current_setting('iceslab.awg_owner_writer',true) IS DISTINCT FROM 'v1' THEN
        RAISE EXCEPTION 'AWG account version writer required' USING ERRCODE='55000';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER require_awg_version_writer BEFORE INSERT OR UPDATE ON panel.awg_deliveries
    FOR EACH ROW EXECUTE FUNCTION panel.require_awg_owner_writer();

-- +goose Down
LOCK TABLE panel.awg_devices IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT FROM panel.awg_devices) OR EXISTS (SELECT FROM panel.awg_owner_epochs) THEN
        RAISE EXCEPTION 'cannot discard AWG owner history';
    END IF;
    IF to_regclass('public.users') IS NOT NULL THEN
        DROP TRIGGER IF EXISTS iceslab_awg_owner_epoch ON public.users;
    END IF;
END;
$$;
-- +goose StatementEnd
DROP TRIGGER require_awg_version_writer ON panel.awg_deliveries;
DROP FUNCTION panel.require_awg_owner_writer();
DROP FUNCTION panel.awg_owner_version(uuid);
DROP FUNCTION panel.install_awg_owner_hook();
DROP FUNCTION panel.bump_awg_owner_epoch();
ALTER TABLE panel.awg_devices DROP COLUMN owner_version;
DROP TABLE panel.awg_owner_epochs;
