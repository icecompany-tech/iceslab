-- name: Bindings :many
SELECT b.id, b.profile_id, b.node_id, b.port, b.transport, b.public_host, b.public_port, b.overrides, b.enabled,
       b.created_at, b.updated_at, p.protocol, p.engine
FROM profile_node_bindings b
JOIN profiles p ON p.id = b.profile_id
WHERE (sqlc.narg(node_id)::uuid IS NULL OR b.node_id = sqlc.narg(node_id)::uuid)
  AND (sqlc.narg(profile_id)::uuid IS NULL OR b.profile_id = sqlc.narg(profile_id)::uuid)
ORDER BY b.node_id, b.port, b.id;

-- name: BindingByID :one
SELECT b.id, b.profile_id, b.node_id, b.port, b.transport, b.public_host, b.public_port, b.overrides, b.enabled,
       b.created_at, b.updated_at, p.protocol, p.engine
FROM profile_node_bindings b
JOIN profiles p ON p.id = b.profile_id
WHERE b.id = $1;

-- name: PortsOnNode :many
SELECT port FROM profile_node_bindings WHERE node_id = $1;