-- +goose Up
-- Store the hash of the complete external challenge transcript, never the
-- probe bytes. Keep the evidence on withdrawal and after release.
ALTER TABLE panel.awg_port_reservations
    ADD COLUMN activation_nonce uuid UNIQUE,
    ADD COLUMN activation_sha256 bytea;

-- +goose StatementBegin
CREATE FUNCTION panel.guard_awg_port_activation() RETURNS trigger LANGUAGE plpgsql AS $body$
BEGIN
    IF TG_OP='INSERT' THEN
        IF NEW.activation_nonce IS NOT NULL OR NEW.activation_sha256 IS NOT NULL THEN
            RAISE EXCEPTION 'premature AWG port activation' USING ERRCODE='23514';
        END IF;
    ELSIF OLD.phase='applying' AND NEW.phase='active' THEN
        IF OLD.revision<>2 OR NEW.revision<>3 OR NEW.activation_nonce IS NULL
           OR NEW.activation_nonce='00000000-0000-0000-0000-000000000000'::uuid
           OR NEW.activation_sha256 IS NULL OR octet_length(NEW.activation_sha256)<>32
           OR NEW.activation_sha256=decode(repeat('00',32),'hex')
           OR NOT EXISTS (SELECT FROM panel.native_gre_journal j
             WHERE j.link_id::text=OLD.proof#>>'{Proof,LinkID}' AND j.status='active'
               AND j.revision::text=OLD.proof#>>'{Request,RouteRevision}'
               AND j.plan_sha256=OLD.route_sha256
               AND j.valid_until>clock_timestamp()+interval '500 milliseconds') THEN
            RAISE EXCEPTION 'missing AWG port activation evidence' USING ERRCODE='55000';
        END IF;
    ELSIF ROW(NEW.activation_nonce,NEW.activation_sha256)
           IS DISTINCT FROM ROW(OLD.activation_nonce,OLD.activation_sha256) THEN
        RAISE EXCEPTION 'immutable AWG port activation' USING ERRCODE='23514';
    END IF;
    RETURN NEW;
END;
$body$;
-- +goose StatementEnd
CREATE TRIGGER guard_awg_port_activation BEFORE INSERT OR UPDATE ON panel.awg_port_reservations
    FOR EACH ROW EXECUTE FUNCTION panel.guard_awg_port_activation();

-- +goose Down
-- +goose StatementBegin
DO $body$
BEGIN
    LOCK TABLE panel.awg_port_reservations IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT FROM panel.awg_port_reservations WHERE activation_nonce IS NOT NULL) THEN
        RAISE EXCEPTION 'cannot discard AWG port activation evidence' USING ERRCODE='55000';
    END IF;
END;
$body$;
-- +goose StatementEnd
DROP TRIGGER guard_awg_port_activation ON panel.awg_port_reservations;
DROP FUNCTION panel.guard_awg_port_activation();
ALTER TABLE panel.awg_port_reservations DROP COLUMN activation_nonce, DROP COLUMN activation_sha256;
