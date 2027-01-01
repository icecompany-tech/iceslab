-- name: Hosts :many
SELECT h.id, h.binding_id, h.remark, h.priority, h.enabled, h.address_override, h.port_override, h.sni_override,
       h.host_header_override, h.path_override, h.fingerprint_override, h.alpn, h.allow_insecure, h.security_layer,
       h.disable_for_formats, h.server_description, h.is_hidden, h.created_at, h.updated_at, h.link_changed_at,
       b.node_id, b.profile_id, b.link_changed_at AS binding_link_changed_at, p.link_changed_at AS profile_link_changed_at
FROM hosts h
JOIN profile_node_bindings b ON b.id = h.binding_id
JOIN profiles p ON p.id = b.profile_id
WHERE (sqlc.narg(binding_id)::uuid IS NULL OR h.binding_id = sqlc.narg(binding_id)::uuid)
  AND (sqlc.narg(profile_id)::uuid IS NULL OR b.profile_id = sqlc.narg(profile_id)::uuid)
  AND (sqlc.narg(node_id)::uuid IS NULL OR b.node_id = sqlc.narg(node_id)::uuid)
  AND (sqlc.narg(host_id)::uuid IS NULL OR h.id = sqlc.narg(host_id)::uuid)
ORDER BY h.priority, h.binding_id, h.created_at, h.id;
-- name: Profiles :many
SELECT p.id, p.name, p.protocol, p.engine, p.awg_protocol, p.description, p.config, p.enabled, p.created_at, p.updated_at,
       (SELECT count(*) FROM profile_node_bindings b WHERE b.profile_id = p.id)::int AS binding_count
FROM profiles p
WHERE (sqlc.narg(protocol)::text IS NULL OR p.protocol = sqlc.narg(protocol)::text)
  AND (sqlc.narg(profile_id)::uuid IS NULL OR p.id = sqlc.narg(profile_id)::uuid)
ORDER BY p.protocol, p.name;

-- name: ServingBindings :many
SELECT b.id, b.node_id, h.id AS host_id
FROM profile_node_bindings b
LEFT JOIN hosts h ON h.binding_id = b.id AND h.enabled
WHERE b.profile_id = @profile_id AND b.enabled;
-- name: HostsByEngine :many
SELECT b.node_id, p.protocol, p.engine, count(*)::int AS hosts
FROM hosts h
JOIN profile_node_bindings b ON b.id = h.binding_id
JOIN profiles p ON p.id = b.profile_id
WHERE h.enabled AND b.enabled AND b.node_id = ANY(@node_ids::uuid[])
GROUP BY b.node_id, p.protocol, p.engine;

-- name: PushedBindings :many
SELECT b.id, b.port, b.overrides, p.id AS profile_id, p.name, p.protocol, p.engine, p.awg_protocol, p.config
FROM profile_node_bindings b
JOIN profiles p ON p.id = b.profile_id
WHERE b.node_id = @node_id AND b.enabled AND p.enabled
ORDER BY b.port, b.id;

-- name: ServedBindingsOn :many
SELECT b.id, b.node_id, b.profile_id, b.port, p.protocol, p.awg_protocol,
       CASE WHEN p.protocol = 'amneziawg' THEN COALESCE(p.config ->> 'subnet', @awg_default_subnet::text)
            ELSE '' END::text AS awg_profile_subnet,
       CASE WHEN p.protocol = 'amneziawg' THEN COALESCE(
           CASE WHEN jsonb_typeof(b.overrides) = 'object' AND b.overrides ? 'subnet'
                THEN b.overrides ->> 'subnet' ELSE p.config ->> 'subnet' END, '')
            ELSE '' END::text AS awg_effective_subnet,
       COALESCE(array_agg(h.id ORDER BY h.id) FILTER (WHERE h.id IS NOT NULL), '{}')::uuid[] AS host_ids
FROM profile_node_bindings b
JOIN profiles p ON p.id = b.profile_id
LEFT JOIN hosts h ON h.binding_id = b.id AND h.enabled
WHERE b.node_id = ANY(@node_ids::uuid[]) AND b.enabled AND p.enabled
GROUP BY b.id, p.id
ORDER BY b.node_id, b.port, b.id;

-- name: LockAWGProfileSubnet :one
-- A concurrent profile edit cannot change this subnet before allocation commits.
SELECT coalesce(config ->> 'subnet', sqlc.arg(default_subnet)::text)::text AS subnet
FROM profiles
WHERE id = sqlc.arg(profile_id) AND protocol = 'amneziawg' AND enabled
FOR SHARE;

-- The parent profile/node (when present) is already locked by the writer.
-- Lock children before inspecting ACLs, so no FK insert can add another
-- binding, host or selection between the check and the cascading delete.
-- name: LockRemovalBindings :many
SELECT b.id FROM profile_node_bindings b
WHERE b.id = sqlc.narg(binding_id)::uuid
   OR b.node_id = sqlc.narg(node_id)::uuid
   OR b.profile_id = sqlc.narg(profile_id)::uuid
ORDER BY b.id FOR UPDATE OF b;

-- name: LockRemovalHosts :many
SELECT h.id FROM hosts h
WHERE h.binding_id = ANY(sqlc.arg(binding_ids)::uuid[])
ORDER BY h.id FOR UPDATE OF h;

-- name: LockHostSelectionSquads :many
SELECT g.id FROM groups g
WHERE EXISTS (
    SELECT 1 FROM group_hosts gh
    WHERE gh.group_id = g.id AND gh.host_id = ANY(sqlc.arg(host_ids)::uuid[])
)
ORDER BY g.id FOR UPDATE OF g;

-- New READ COMMITTED snapshot after waiting for concurrent squad edits.
-- No selection means all hosts of every remaining profile, even future ones.
-- name: WidenedHostSelections :many
SELECT g.id FROM groups g
WHERE g.id = ANY(sqlc.arg(squad_ids)::uuid[])
  AND EXISTS (
    SELECT 1 FROM group_profiles gp
    WHERE gp.group_id = g.id AND gp.profile_id IS DISTINCT FROM sqlc.narg(removed_profile_id)::uuid
  )
  AND EXISTS (
    SELECT 1 FROM group_hosts gh
    WHERE gh.group_id = g.id AND gh.host_id = ANY(sqlc.arg(host_ids)::uuid[])
  )
  AND NOT EXISTS (
    SELECT 1 FROM group_hosts gh
    WHERE gh.group_id = g.id AND NOT (gh.host_id = ANY(sqlc.arg(host_ids)::uuid[]))
  )
ORDER BY g.id;

-- name: DeleteNodeBindings :exec
DELETE FROM profile_node_bindings WHERE node_id = @node_id;

-- name: NodePortBindings :many
SELECT b.port, b.transport, p.name
FROM profile_node_bindings b JOIN profiles p ON p.id = b.profile_id
WHERE b.node_id = @node_id AND b.port = @port
 AND (sqlc.narg(except_id)::uuid IS NULL OR b.id <> sqlc.narg(except_id)::uuid)
ORDER BY b.id;
