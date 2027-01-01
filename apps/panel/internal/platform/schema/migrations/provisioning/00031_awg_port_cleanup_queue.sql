-- +goose Up
-- Scheduling is disposable. Only the immutable withdrawal and the node's
-- authenticated cleanup record can authorize release.
CREATE TABLE panel.awg_port_cleanup_queue (
    reservation_id uuid PRIMARY KEY REFERENCES panel.awg_port_reservations(id),
    next_attempt_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX awg_port_cleanup_due ON panel.awg_port_cleanup_queue (next_attempt_at, reservation_id);

-- +goose StatementBegin
CREATE FUNCTION panel.schedule_awg_port_cleanup() RETURNS trigger LANGUAGE plpgsql AS $body$
BEGIN
    IF NEW.phase='withdrawing' AND NEW.installation_id IS NOT NULL THEN
        INSERT INTO panel.awg_port_cleanup_queue(reservation_id) VALUES (NEW.id);
    ELSIF NEW.phase='released' THEN
        DELETE FROM panel.awg_port_cleanup_queue WHERE reservation_id=NEW.id;
    END IF;
    RETURN NEW;
END;
$body$;
-- +goose StatementEnd
CREATE TRIGGER schedule_awg_port_cleanup AFTER UPDATE OF phase ON panel.awg_port_reservations
    FOR EACH ROW WHEN (OLD.phase IS DISTINCT FROM NEW.phase)
    EXECUTE FUNCTION panel.schedule_awg_port_cleanup();

-- Never infer installation identity for legacy or unsent rows.
INSERT INTO panel.awg_port_cleanup_queue(reservation_id)
SELECT id FROM panel.awg_port_reservations
WHERE phase='withdrawing' AND installation_id IS NOT NULL;

-- +goose Down
DROP TRIGGER schedule_awg_port_cleanup ON panel.awg_port_reservations;
DROP FUNCTION panel.schedule_awg_port_cleanup();
DROP TABLE panel.awg_port_cleanup_queue;
