-- name: Policies :many
SELECT id, name, description, created_at, updated_at
FROM node_policies
ORDER BY name;

-- name: PolicyByID :one
SELECT id, name, description, created_at, updated_at
FROM node_policies
WHERE id = $1;

-- name: Rules :many
SELECT r.id, r.policy_id, r.position, r.enabled, r.match_domain, r.match_ip, r.match_port,
       r.match_protocol, r.match_network, r.action_kind, r.action_direction_id,
       d.tag AS direction_tag, d.country_code AS direction_country
FROM node_policy_rules r
LEFT JOIN cascade_directions d ON d.id = r.action_direction_id
WHERE r.policy_id = ANY(@policy_ids::uuid[])
ORDER BY r.policy_id, r.position, r.id;

-- name: NodeCounts :many
SELECT policy_id, count(*) AS nodes
FROM nodes
WHERE policy_id = ANY(@policy_ids::uuid[])
GROUP BY policy_id;