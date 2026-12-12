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

-- name: DeleteBinding :one
DELETE FROM profile_node_bindings
WHERE id = $1
RETURNING id, profile_id, node_id;

-- name: CreateProfile :one
SELECT protocol, config, engine, awg_protocol
FROM profiles
WHERE id = @id
FOR SHARE;

-- name: CreateNode :one
SELECT name
FROM nodes
WHERE id = @id AND deleted_at IS NULL
FOR UPDATE;

-- name: BindingSocketOwner :one
SELECT p.name
FROM profile_node_bindings b
JOIN profiles p ON p.id = b.profile_id
WHERE b.node_id = @node_id AND b.port = @port AND b.transport = @transport
FOR SHARE OF b,p;

-- name: InsertBinding :one
INSERT INTO profile_node_bindings
    (profile_id, node_id, port, public_host, public_port, overrides, transport, enabled)
VALUES
    (@profile_id, @node_id, @port, sqlc.narg(public_host), sqlc.narg(public_port), @overrides, @transport, @enabled)
ON CONFLICT (node_id, port, transport) DO NOTHING
RETURNING id;

-- name: InsertDefaultHost :exec
INSERT INTO hosts (binding_id, remark, priority, enabled, updated_at)
VALUES (@binding_id, 'Default', 0, true, now());
-- name: LockReorderHosts :many
SELECT id FROM hosts WHERE id = ANY(@ids::uuid[]) ORDER BY id FOR UPDATE;

-- name: ReorderCatalogHosts :many
UPDATE hosts AS h
SET priority = (o.pos - 1)::integer, updated_at = date_trunc('milliseconds', statement_timestamp())
FROM unnest(@ids::uuid[]) WITH ORDINALITY AS o(id,pos)
WHERE h.id = o.id
RETURNING h.*;
