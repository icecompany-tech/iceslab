-- name: Nodes :many
SELECT id, name, address, protocol, status, country_code, last_status_change
FROM nodes WHERE deleted_at IS NULL ORDER BY name;
