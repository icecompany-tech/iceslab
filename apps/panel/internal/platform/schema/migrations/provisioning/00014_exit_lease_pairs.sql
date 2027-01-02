-- +goose Up
ALTER TABLE panel.exit_leases
    ADD COLUMN paired_lease_id uuid,
    ADD COLUMN paired_protocol text GENERATED ALWAYS AS (
        CASE WHEN paired_lease_id IS NOT NULL THEN
            CASE protocol
                WHEN 'xray' THEN 'amneziawg'
                WHEN 'amneziawg' THEN 'xray'
            END
        END
    ) STORED,
    ADD CONSTRAINT exit_leases_pair_scope CHECK (
        paired_lease_id IS NULL OR (
            resource_scope = 'personal'
            AND protocol IN ('xray', 'amneziawg')
            AND owner_id = user_id AND user_id <> ''
            AND node_id <> '' AND candidate_id <> ''
            AND id <> paired_lease_id
            AND family(public_ip) = 4 AND masklen(public_ip) = 32
        )
    ),
    ADD CONSTRAINT exit_leases_pair_identity
        UNIQUE (id, paired_lease_id, user_id, node_id, candidate_id, public_ip, protocol);

-- The reciprocal key requires both halves to agree by commit. An unpaired
-- row has a NULL paired_lease_id and does not participate in this foreign key.
ALTER TABLE panel.exit_leases
    ADD CONSTRAINT exit_leases_pair_fk
    FOREIGN KEY (paired_lease_id, id, user_id, node_id, candidate_id, public_ip, paired_protocol)
    REFERENCES panel.exit_leases (id, paired_lease_id, user_id, node_id, candidate_id, public_ip, protocol)
    DEFERRABLE INITIALLY DEFERRED;

-- +goose StatementBegin
CREATE FUNCTION panel.prevent_exit_lease_pair_changes() RETURNS trigger
LANGUAGE plpgsql AS $body$
BEGIN
    IF TG_OP = 'INSERT' THEN
        -- Both protocol slots must be free when creating a pair, even if
        -- the caller intends to release one half in the same transaction.
        IF NEW.paired_lease_id IS NOT NULL AND NEW.state <> 'reserved' THEN
            RAISE EXCEPTION 'paired exit lease must start reserved' USING ERRCODE = '23514';
        END IF;
        RETURN NEW;
    END IF;

    IF NEW.paired_lease_id IS DISTINCT FROM OLD.paired_lease_id
       OR (OLD.paired_lease_id IS NOT NULL AND
           ROW(NEW.id, NEW.operation_key, NEW.owner_id, NEW.user_id, NEW.candidate_id, NEW.node_id, NEW.public_ip, NEW.protocol)
           IS DISTINCT FROM
           ROW(OLD.id, OLD.operation_key, OLD.owner_id, OLD.user_id, OLD.candidate_id, OLD.node_id, OLD.public_ip, OLD.protocol))
    THEN
        RAISE EXCEPTION 'exit lease pair identity is immutable' USING ERRCODE = '23514';
    END IF;
    IF OLD.paired_lease_id IS NOT NULL AND OLD.state = 'released' AND NEW.state <> 'released' THEN
        RAISE EXCEPTION 'released paired exit lease cannot be reopened' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$body$;
-- +goose StatementEnd

CREATE TRIGGER prevent_exit_lease_pair_changes
    BEFORE INSERT OR UPDATE ON panel.exit_leases
    FOR EACH ROW EXECUTE FUNCTION panel.prevent_exit_lease_pair_changes();

-- An unpaired lease consumes both protocol slots at the same public IP.
CREATE UNIQUE INDEX exit_leases_live_public_ip_xray
    ON panel.exit_leases (public_ip)
    WHERE state <> 'released' AND (paired_lease_id IS NULL OR protocol = 'xray');
CREATE UNIQUE INDEX exit_leases_live_public_ip_amneziawg
    ON panel.exit_leases (public_ip)
    WHERE state <> 'released' AND (paired_lease_id IS NULL OR protocol = 'amneziawg');
DROP INDEX panel.exit_leases_live_public_ip;

-- +goose Down
LOCK TABLE panel.exit_leases IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $body$
BEGIN
    IF EXISTS (SELECT FROM panel.exit_leases WHERE paired_lease_id IS NOT NULL) THEN
        RAISE EXCEPTION 'cannot discard exit lease pair history' USING ERRCODE='55000';
    END IF;
END;
$body$;
-- +goose StatementEnd

CREATE UNIQUE INDEX exit_leases_live_public_ip
    ON panel.exit_leases (public_ip)
    WHERE state <> 'released';
DROP INDEX panel.exit_leases_live_public_ip_xray;
DROP INDEX panel.exit_leases_live_public_ip_amneziawg;

DROP TRIGGER prevent_exit_lease_pair_changes ON panel.exit_leases;
DROP FUNCTION panel.prevent_exit_lease_pair_changes();
ALTER TABLE panel.exit_leases
    DROP CONSTRAINT exit_leases_pair_fk,
    DROP CONSTRAINT exit_leases_pair_identity,
    DROP CONSTRAINT exit_leases_pair_scope,
    DROP COLUMN paired_protocol,
    DROP COLUMN paired_lease_id;
