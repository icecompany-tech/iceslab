-- name: AllSquads :many
SELECT id, name, hwid_device_limit, routing_preset, custom_routing_preset_id
FROM groups
ORDER BY id;
