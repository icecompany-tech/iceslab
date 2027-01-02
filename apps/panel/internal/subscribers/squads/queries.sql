-- name: AllSquads :many
SELECT g.id, g.name, g.hwid_device_limit, g.routing_preset, g.custom_routing_preset_id,
       ARRAY(SELECT gp.profile_id::text FROM group_profiles gp
             WHERE gp.group_id = g.id ORDER BY gp.profile_id)::text[] AS profile_ids,
       ARRAY(SELECT gh.host_id::text FROM group_hosts gh
             WHERE gh.group_id = g.id ORDER BY gh.host_id)::text[] AS host_ids
FROM groups g
WHERE sqlc.narg(subscriber_id)::uuid IS NULL OR EXISTS (SELECT 1 FROM group_members gm WHERE gm.group_id=g.id AND gm.user_id=sqlc.narg(subscriber_id)::uuid)
ORDER BY g.id;

-- name: Squads :many
SELECT id, name, description, routing_preset, custom_routing_preset_id, hwid_device_limit, created_at, updated_at
FROM groups
ORDER BY display_order, id;

-- name: SquadByID :one
SELECT id, name, description, routing_preset, custom_routing_preset_id, hwid_device_limit, created_at, updated_at
FROM groups
WHERE id = $1;

-- name: Profiles :many
SELECT group_id, profile_id FROM group_profiles
WHERE group_id = ANY(@group_ids::uuid[])
ORDER BY group_id, profile_id;

-- name: Hosts :many
SELECT group_id, host_id FROM group_hosts
WHERE group_id = ANY(@group_ids::uuid[])
ORDER BY group_id, host_id;

-- name: Policies :many
SELECT group_id, policy_id FROM group_route_policies
WHERE group_id = ANY(@group_ids::uuid[])
ORDER BY group_id, policy_id;

-- name: Exits :many
SELECT group_id, cascade_id, direction_id, exit_node_id
FROM group_cascade_exits
WHERE group_id = ANY(@group_ids::uuid[])
ORDER BY group_id, cascade_id, direction_id, exit_node_id;

-- name: CascadesOff :many
SELECT group_id, cascade_id FROM group_cascades_off
WHERE group_id = ANY(@group_ids::uuid[])
ORDER BY group_id, cascade_id;

-- name: MemberCounts :many
SELECT m.group_id, count(*) AS members
FROM group_members m
JOIN users u ON u.id = m.user_id
WHERE m.group_id = ANY(@group_ids::uuid[]) AND u.deleted_at IS NULL
GROUP BY m.group_id;

-- name: LockSquadOrder :exec
LOCK TABLE groups IN SHARE ROW EXCLUSIVE MODE;

-- name: SquadOrder :many
SELECT id FROM groups ORDER BY display_order, id;

-- name: SaveSquadOrder :exec
UPDATE groups AS g SET display_order = desired.position::integer
FROM unnest(@ids::uuid[]) WITH ORDINALITY AS desired(id, position)
WHERE g.id = desired.id AND g.display_order <> desired.position;

-- Take the same row locks as the grant foreign keys, before locking the
-- squad. Catalog removal locks the profile/hosts first and the squad last.
-- name: LockGrantProfiles :exec
SELECT p.id FROM profiles p WHERE p.id = ANY(@ids::uuid[])
ORDER BY p.id FOR KEY SHARE OF p;

-- name: LockGrantHosts :exec
SELECT h.id FROM hosts h WHERE h.id = ANY(@ids::uuid[])
ORDER BY h.id FOR KEY SHARE OF h;

-- name: LockEditedSquad :one
SELECT id FROM groups WHERE id = $1 FOR UPDATE;

-- name: SquadNameTaken :one
SELECT EXISTS(SELECT 1 FROM groups WHERE name = @name AND id <> @except_id::uuid);

-- name: SquadMembersForEdit :many
SELECT gm.user_id, (u.deleted_at IS NULL AND u.status = 'active')::boolean AS active
FROM group_members gm JOIN users u ON u.id = gm.user_id WHERE gm.group_id = $1 ORDER BY gm.user_id;

-- name: AddSquad :exec
INSERT INTO groups (id, name, description, routing_preset, custom_routing_preset_id, hwid_device_limit, created_at, updated_at)
VALUES (@id,@name,@description,@routing_preset,@custom_routing_preset_id,@hwid_device_limit,
        date_trunc('milliseconds', statement_timestamp()), date_trunc('milliseconds', statement_timestamp()));

-- name: EditSquad :exec
UPDATE groups SET name=coalesce(sqlc.narg(name)::varchar,name),
description=CASE WHEN @set_description::boolean THEN sqlc.narg(description)::text ELSE description END,
routing_preset=CASE WHEN @set_routing_preset::boolean THEN sqlc.narg(routing_preset)::varchar ELSE routing_preset END,
custom_routing_preset_id=CASE WHEN @set_custom_preset::boolean THEN sqlc.narg(custom_routing_preset_id)::uuid ELSE custom_routing_preset_id END,
hwid_device_limit=CASE WHEN @set_hwid::boolean THEN sqlc.narg(hwid_device_limit)::integer ELSE hwid_device_limit END,
updated_at=date_trunc('milliseconds',statement_timestamp())
WHERE id = @id;

-- name: RemoveSquad :exec
DELETE FROM groups WHERE id=$1;

-- name: RestoreOrphanMemberships :exec
INSERT INTO group_members (group_id, user_id)
SELECT @all_squad::uuid, candidates.user_id FROM unnest(@users::uuid[]) AS candidates(user_id)
WHERE NOT EXISTS (SELECT 1 FROM group_members m WHERE m.user_id=candidates.user_id)
ON CONFLICT DO NOTHING;

-- name: ClearSquadProfiles :exec
DELETE FROM group_profiles WHERE group_id=$1;

-- name: SetSquadProfiles :exec
INSERT INTO group_profiles (group_id,profile_id) SELECT @squad_id::uuid,unnest(@ids::uuid[]);

-- name: ClearSquadHosts :exec
DELETE FROM group_hosts WHERE group_id=$1;

-- name: SetSquadHosts :exec
INSERT INTO group_hosts (group_id,host_id) SELECT @squad_id::uuid,unnest(@ids::uuid[]);

-- name: ClearSquadPolicies :exec
DELETE FROM group_route_policies WHERE group_id=$1;

-- name: SetSquadPolicies :exec
INSERT INTO group_route_policies (group_id,policy_id) SELECT @squad_id::uuid,unnest(@ids::uuid[]);

-- name: ClearSquadOff :exec
DELETE FROM group_cascades_off WHERE group_id=$1;

-- name: SetSquadOff :exec
INSERT INTO group_cascades_off (group_id,cascade_id) SELECT @squad_id::uuid,unnest(@ids::uuid[]);

-- name: ClearSquadExits :exec
DELETE FROM group_cascade_exits WHERE group_id=$1;

-- name: InsertSquadExit :exec
INSERT INTO group_cascade_exits (group_id,cascade_id,direction_id,exit_node_id)
VALUES (@group_id,@cascade_id,@direction_id,@exit_node_id);
