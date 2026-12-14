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
-- name: LockPolicy :one
SELECT name FROM node_policies WHERE id= @id FOR UPDATE;

-- name: LockPolicyForAttach :one
SELECT name FROM node_policies WHERE id= @id FOR SHARE;

-- name: LockPolicyDirections :many
SELECT id FROM cascade_directions WHERE id=ANY(@ids::uuid[]) ORDER BY id FOR SHARE;

-- name: LockAssignedNodes :many
SELECT id,name,warp_enabled, (deleted_at IS NOT NULL)::boolean AS removed
FROM nodes WHERE policy_id= @id::uuid ORDER BY id FOR UPDATE;

-- name: PolicyFitFailures :many
SELECT n.name AS node_name, r.action_kind, (legs.ct)::bigint AS leg_count
FROM nodes n JOIN node_policy_rules r ON r.policy_id=n.policy_id
LEFT JOIN cascade_directions d ON d.id=r.action_direction_id
CROSS JOIN LATERAL (SELECT count(*) AS ct FROM cascade_links l WHERE l.cascade_id=d.cascade_id AND l.from_node_id=n.id AND l.direction_tag=d.tag) legs
WHERE n.policy_id= @id::uuid AND n.deleted_at IS NULL AND r.enabled
AND ((r.action_kind='warp' AND NOT n.warp_enabled) OR (r.action_kind='cascade' AND d.id IS NOT NULL AND legs.ct<>1))
ORDER BY n.id,r.position,r.id LIMIT 1;

-- name: PolicyFitForNode :many
SELECT r.action_kind, (legs.ct)::bigint AS leg_count
FROM node_policy_rules r
LEFT JOIN cascade_directions d ON d.id=r.action_direction_id
CROSS JOIN LATERAL (SELECT count(*) AS ct
                    FROM cascade_links l
                    WHERE l.cascade_id=d.cascade_id
                      AND l.from_node_id=sqlc.arg(node_id)::uuid
                      AND l.direction_tag=d.tag) legs
JOIN nodes n ON n.id=sqlc.arg(node_id)::uuid AND n.deleted_at IS NULL
WHERE r.policy_id=sqlc.arg(policy_id)::uuid AND r.enabled
  AND ((r.action_kind='warp' AND NOT n.warp_enabled)
       OR (r.action_kind='cascade' AND d.id IS NOT NULL AND legs.ct<>1))
ORDER BY r.position,r.id
LIMIT 1;

-- name: InsertPolicy :one
INSERT INTO node_policies(id,name,description,created_at,updated_at)
VALUES(gen_random_uuid(),@name,sqlc.narg(description)::text,date_trunc('milliseconds',statement_timestamp()),date_trunc('milliseconds',statement_timestamp())) RETURNING id;

-- name: EditPolicy :exec
UPDATE node_policies SET name=coalesce(sqlc.narg(name)::text,name),
description=CASE WHEN @set_description::boolean THEN sqlc.narg(description)::text ELSE description END,
updated_at=date_trunc('milliseconds',statement_timestamp()) WHERE id= @id;

-- name: ClearPolicyRules :exec
DELETE FROM node_policy_rules WHERE policy_id= @id;

-- name: AddPolicyRule :exec
INSERT INTO node_policy_rules(id,policy_id,position,enabled,match_domain,match_ip,match_port,match_protocol,match_network,action_kind,action_direction_id,updated_at)
VALUES(gen_random_uuid(),@policy_id,@position,@enabled,@domains::text[],@ips::text[],sqlc.narg(port)::text,@protocols::text[],sqlc.narg(network)::text,@action_kind,sqlc.narg(direction_id)::uuid,statement_timestamp());

-- name: DeletePolicy :exec
DELETE FROM node_policies WHERE id= @id;
