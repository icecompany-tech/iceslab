-- +goose Up
-- The agent exposes a single protocol across all inputs. Serialize first
-- use by node, including bindings attached or re-enabled after enrollment.
-- Per-binding readiness remains in awg_binding_modes. A mixed legacy node
-- cannot be migrated implicitly: the primary key rejects ambiguous history.
LOCK TABLE panel.awg_binding_modes IN ACCESS EXCLUSIVE MODE;
CREATE TABLE panel.awg_node_protocols (
    node_id uuid PRIMARY KEY,
    leased boolean NOT NULL
);
INSERT INTO panel.awg_node_protocols(node_id,leased)
SELECT DISTINCT node_id,leased FROM panel.awg_binding_modes;
CREATE TRIGGER guard_awg_node_protocol BEFORE DELETE OR UPDATE ON panel.awg_node_protocols
    FOR EACH ROW EXECUTE FUNCTION panel.guard_awg_binding_mode();

-- Even older v2 writers pass through the unique key, so a concurrent
-- first issue cannot commit a conflicting mode from a stale snapshot.
-- +goose StatementBegin
CREATE FUNCTION panel.claim_awg_node_protocol() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO panel.awg_node_protocols(node_id,leased)
    VALUES(NEW.node_id,NEW.leased)
    ON CONFLICT DO NOTHING;
    IF NOT EXISTS (SELECT FROM panel.awg_node_protocols
        WHERE node_id=NEW.node_id AND leased=NEW.leased) THEN
        RAISE EXCEPTION 'AWG delivery protocol already reserved' USING ERRCODE='55000';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER claim_awg_node_protocol BEFORE INSERT ON panel.awg_binding_modes
    FOR EACH ROW EXECUTE FUNCTION panel.claim_awg_node_protocol();

-- +goose Down
LOCK TABLE panel.awg_binding_modes, panel.awg_node_protocols IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT FROM panel.awg_node_protocols WHERE leased) THEN
        RAISE EXCEPTION 'cannot discard AWG protocol reservation' USING ERRCODE='55000';
    END IF;
END;
$$;
-- +goose StatementEnd
DROP TRIGGER claim_awg_node_protocol ON panel.awg_binding_modes;
DROP FUNCTION panel.claim_awg_node_protocol();
DROP TABLE panel.awg_node_protocols;
