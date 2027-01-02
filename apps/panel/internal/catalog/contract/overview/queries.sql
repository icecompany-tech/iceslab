-- name: Profiles :many
SELECT id, protocol, enabled FROM profiles ORDER BY protocol;

-- name: BindingCounts :many
SELECT node_id, count(*) AS inbounds FROM profile_node_bindings GROUP BY node_id;

-- name: HostCount :one
SELECT count(*) FROM hosts;
