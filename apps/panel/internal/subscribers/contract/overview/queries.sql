-- name: StatusCounts :many
SELECT status, count(*) AS users FROM users WHERE deleted_at IS NULL GROUP BY status;

-- name: DeletedIDs :many
SELECT id FROM users WHERE deleted_at IS NOT NULL;

-- name: ProtocolUsers :many
WITH profile_protocols AS (
    SELECT unnest(@profiles::uuid[]) AS id, unnest(@protocols::text[]) AS protocol
)
SELECT p.protocol::text AS protocol, count(DISTINCT u.id) AS users
FROM profile_protocols p JOIN group_profiles gp ON gp.profile_id = p.id
JOIN group_members gm ON gm.group_id = gp.group_id JOIN users u ON u.id = gm.user_id
WHERE u.deleted_at IS NULL GROUP BY p.protocol;

-- name: Usernames :many
SELECT id, username FROM users WHERE id = ANY(@ids::uuid[]);

-- name: SquadCount :one
SELECT count(*) FROM groups;
