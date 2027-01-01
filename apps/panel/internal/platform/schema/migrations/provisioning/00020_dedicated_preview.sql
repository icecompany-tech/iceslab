-- +goose Up
-- Private migrations can precede the public catalog. Delayed name resolution
-- also means a missing catalog fails the preview instead of reporting zero.
-- Use the same views as the two admission guards. A single chain may contain
-- multiple links and roles for the same node.
-- +goose StatementBegin
CREATE FUNCTION panel.dedicated_cascade_count(target uuid) RETURNS bigint
LANGUAGE plpgsql STABLE STRICT AS $body$
BEGIN
    RETURN (SELECT count(DISTINCT cascade_id) FROM panel.dedicated_cascade_nodes WHERE node_id = target);
END;
$body$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION panel.dedicated_native_count(target uuid) RETURNS bigint
LANGUAGE plpgsql STABLE STRICT AS $body$
BEGIN
    RETURN (SELECT count(DISTINCT link_id) FROM panel.dedicated_native_nodes WHERE node_id = target);
END;
$body$;
-- +goose StatementEnd

-- +goose Down
DROP FUNCTION panel.dedicated_native_count(uuid);
DROP FUNCTION panel.dedicated_cascade_count(uuid);
