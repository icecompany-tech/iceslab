-- name: SquadsOfProfiles :many
SELECT group_id, profile_id
FROM group_profiles
WHERE profile_id = ANY(@profile_ids::uuid[]);

-- name: HostRowsOfSquads :many
SELECT group_id, host_id
FROM group_hosts
WHERE group_id = ANY(@group_ids::uuid[]);

-- name: MembersOfSquads :many
SELECT m.group_id, m.user_id, u.status
FROM group_members m
JOIN users u ON u.id = m.user_id
WHERE m.group_id = ANY(@group_ids::uuid[]) AND u.deleted_at IS NULL;
-- name: UserPresetColumns :one
SELECT routing_preset, custom_routing_preset_id
FROM users
WHERE id = @id AND deleted_at IS NULL;

-- name: SquadPresetColumnsOfUser :many
SELECT g.routing_preset, g.custom_routing_preset_id
FROM group_members m
JOIN groups g ON g.id = m.group_id
WHERE m.user_id = @user_id;

-- name: UsersByIDs :many
SELECT id, username, status
FROM users
WHERE id = ANY(@ids::uuid[]);

-- name: UsersByNames :many
SELECT id, username, status
FROM users
WHERE username = ANY(@names::text[])
ORDER BY deleted_at ASC NULLS FIRST, created_at DESC;

-- name: CountActiveSubscriptions :one
SELECT count(*)::bigint FROM users
WHERE deleted_at IS NULL AND sub_revoked_at IS NULL AND status='active';

-- name: LockJournalSubjects :many
SELECT id FROM users WHERE id = ANY(sqlc.arg(user_ids)::uuid[]) AND deleted_at IS NULL
ORDER BY id FOR KEY SHARE;

-- name: TouchJournalDevice :exec
UPDATE hwid_user_devices
SET last_seen_at = sqlc.arg(seen_at)::timestamptz,
    client_family = COALESCE(NULLIF(sqlc.arg(client_family)::text, ''), client_family)
WHERE user_id = sqlc.arg(user_id)::uuid
  AND encode(sha256(convert_to(user_id::text, 'UTF8') || decode('00', 'hex') || convert_to(hwid, 'UTF8')), 'hex') = sqlc.arg(device_hash)::text
  AND last_seen_at <= sqlc.arg(seen_at)::timestamptz
  AND first_seen_at <= sqlc.arg(seen_at)::timestamptz;

-- name: MembershipUser :one
SELECT u.id,u.short_id,u.username,u.hysteria_password,u.naive_password,u.xray_uuid,u.amneziawg_public_key,
       ARRAY(SELECT m.group_id FROM group_members m WHERE m.user_id=u.id ORDER BY m.group_id)::uuid[] AS groups
FROM users u
WHERE u.id = @user_id AND u.status='active' AND u.deleted_at IS NULL
  AND (u.expire_at IS NULL OR u.expire_at > sqlc.arg(as_of)::timestamptz);

-- name: MembershipPeerIPs :many
SELECT profile_id, ip FROM amneziawg_peers WHERE user_id = @user_id;

-- name: NodeRosterMemberships :many
-- The full push includes every active, unexpired user, even without a squad.
SELECT u.id AS user_id, m.group_id
FROM users u LEFT JOIN group_members m ON m.user_id=u.id
WHERE u.deleted_at IS NULL AND u.status='active'
  AND (u.expire_at IS NULL OR u.expire_at > sqlc.arg(as_of)::timestamptz)
ORDER BY u.id, m.group_id;

-- name: ActiveMemberships :many
SELECT m.user_id, m.group_id
FROM group_members m
JOIN users u ON u.id = m.user_id
WHERE u.deleted_at IS NULL AND u.status = 'active'
ORDER BY m.user_id, m.group_id;

-- name: ProfilesOfSquads :many
SELECT group_id, profile_id
FROM group_profiles
WHERE group_id = ANY(@group_ids::uuid[]);

-- name: CascadesOffOfSquads :many
SELECT group_id, cascade_id
FROM group_cascades_off
WHERE group_id = ANY(@group_ids::uuid[]);

-- name: ExitRowsOfSquads :many
SELECT group_id, direction_id, exit_node_id
FROM group_cascade_exits
WHERE group_id = ANY(@group_ids::uuid[]) AND cascade_id = @cascade_id;

-- name: PoliciesOfSquads :many
SELECT group_id, policy_id
FROM group_route_policies
WHERE group_id = ANY(@group_ids::uuid[]);

-- name: LockMembership :exec
SELECT pg_advisory_xact_lock(hashtextextended(sqlc.arg(lock_name)::text, 0));

-- name: LockAWGPeerPool :exec
SELECT pg_advisory_xact_lock(hashtextextended('iceslab.awg-pool:' || sqlc.arg(profile_id)::uuid::text, 0));

-- name: AWGPeerIP :one
SELECT ip FROM amneziawg_peers
WHERE profile_id = sqlc.arg(profile_id) AND user_id = sqlc.arg(user_id);

-- name: TryAllocateAWGPeer :one
WITH free AS (
    SELECT host((sqlc.arg(first_ip)::text::inet) + candidate) AS ip
    FROM generate_series(
        0::bigint,
        least(
            sqlc.arg(last_ip)::text::inet - sqlc.arg(first_ip)::text::inet,
            (SELECT count(*) FROM amneziawg_peers occupied WHERE occupied.profile_id = sqlc.arg(profile_id))
        )
    ) AS candidate
    WHERE NOT EXISTS (
        SELECT 1 FROM amneziawg_peers p
        WHERE p.profile_id = sqlc.arg(profile_id) AND p.ip = host((sqlc.arg(first_ip)::text::inet) + candidate)
    )
    ORDER BY candidate
    LIMIT 1
),
inserted AS (
    INSERT INTO amneziawg_peers (id, profile_id, user_id, ip)
    SELECT gen_random_uuid(), sqlc.arg(profile_id), sqlc.arg(user_id), free.ip
    FROM free
    ON CONFLICT DO NOTHING
    RETURNING ip
)
SELECT free.ip::text AS ip, EXISTS (SELECT 1 FROM inserted)::boolean AS inserted
FROM free;

-- name: AWGPeerCommitSnapshot :one
-- Use the same scope as reachedBindings and the last unambiguous port
-- of the generation as servedAWG. Snapshot the gate only after reservation.
WITH requested_profile AS MATERIALIZED (
    SELECT p.id, p.awg_protocol, p.config
    FROM profiles p
    WHERE p.id = sqlc.arg(profile_id)::uuid AND p.enabled AND p.protocol = 'amneziawg'
    FOR SHARE NOWAIT
),
ranked_bindings AS (
    SELECT b.id, b.profile_id, b.overrides,
           count(*) OVER (PARTITION BY b.port) AS port_count
    FROM profile_node_bindings b
    JOIN profiles p ON p.id = b.profile_id
    CROSS JOIN requested_profile req
    WHERE b.node_id = sqlc.arg(node_id)::uuid AND b.enabled AND p.enabled AND p.protocol = 'amneziawg'
      AND COALESCE(p.awg_protocol = 3, false) = COALESCE(req.awg_protocol = 3, false)
    ORDER BY b.port DESC, b.id DESC
    LIMIT 1
),
entitled_squads AS MATERIALIZED (
    SELECT m.group_id
    FROM group_members m
    JOIN group_profiles gp ON gp.group_id = m.group_id
    JOIN ranked_bindings b ON gp.profile_id = b.profile_id
    WHERE m.user_id = sqlc.arg(user_id)::uuid
      AND b.profile_id = sqlc.arg(profile_id)::uuid
      AND b.port_count = 1
      AND EXISTS (
          SELECT 1 FROM hosts h
          WHERE h.binding_id = b.id AND h.enabled AND (
              NOT EXISTS (SELECT 1 FROM group_hosts all_hosts WHERE all_hosts.group_id = m.group_id)
              OR EXISTS (SELECT 1 FROM group_hosts allowed WHERE allowed.group_id = m.group_id AND allowed.host_id = h.id)
          )
      )
),
cascade_members AS NOT MATERIALIZED (
    SELECT h.cascade_id, h.node_id FROM cascade_hops h
    UNION ALL
    SELECT p.cascade_id, n.node_id FROM cascade_positions p JOIN cascade_position_nodes n ON n.position_id = p.id
    UNION ALL
    SELECT d.cascade_id, n.node_id FROM cascade_directions d JOIN cascade_direction_nodes n ON n.direction_id = d.id
),
off_at_entry AS (
    SELECT off.group_id, c.id, c.created_at
    FROM entitled_squads s
    JOIN group_cascades_off off ON off.group_id = s.group_id
    JOIN cascades c ON c.id = off.cascade_id AND c.enabled
    JOIN cascade_positions p ON p.cascade_id = c.id AND p.position = 0 AND p.entry_protocol = 'amneziawg'
    JOIN cascade_position_nodes n ON n.position_id = p.id AND n.node_id = sqlc.arg(node_id)::uuid
)
SELECT COALESCE(u.amneziawg_public_key, '')::text AS public_key, peer.ip,
       COALESCE(p.config ->> 'subnet', sqlc.arg(default_subnet)::text)::text AS profile_subnet,
       COALESCE(CASE WHEN jsonb_typeof(b.overrides) = 'object' AND b.overrides ? 'subnet'
                     THEN b.overrides ->> 'subnet' ELSE p.config ->> 'subnet' END, '')::text AS effective_subnet
FROM users u
JOIN amneziawg_peers peer ON peer.user_id = u.id AND peer.profile_id = sqlc.arg(profile_id)::uuid
JOIN requested_profile p ON p.id = peer.profile_id
JOIN ranked_bindings b ON b.profile_id = p.id AND b.port_count = 1
JOIN nodes n ON n.id = sqlc.arg(node_id)::uuid
WHERE u.id = sqlc.arg(user_id)::uuid AND u.status = 'active' AND u.deleted_at IS NULL
  AND (u.expire_at IS NULL OR u.expire_at > statement_timestamp())
  AND n.status <> 'disabled' AND n.deleted_at IS NULL AND n.last_inbound_sync_at IS NOT NULL
  AND EXISTS (
      SELECT 1 FROM entitled_squads s
      WHERE NOT EXISTS (
          SELECT 1 FROM off_at_entry off
          WHERE off.group_id = s.group_id
            -- Like Topology's deadOf, any earlier enabled owner makes the
            -- whole overlapping cascade dead, even when that owner is dead.
            AND NOT EXISTS (
                SELECT 1
                FROM cascade_members member
                JOIN cascade_members rival ON rival.node_id = member.node_id
                JOIN cascades older ON older.id = rival.cascade_id AND older.enabled
                WHERE member.cascade_id = off.id AND (older.created_at, older.id) < (off.created_at, off.id)
            )
      )
  );

-- name: InboundRosterUsers :many
SELECT id,short_id,username,hysteria_password,naive_password,xray_uuid,amneziawg_public_key
FROM users
WHERE deleted_at IS NULL AND status='active'
  AND (expire_at IS NULL OR expire_at > sqlc.arg(as_of)::timestamptz)
ORDER BY id;

-- name: InboundRosterPeerIPs :many
SELECT user_id, profile_id, ip FROM amneziawg_peers
WHERE profile_id = ANY(sqlc.arg(profile_ids)::uuid[])
  AND user_id = ANY(sqlc.arg(user_ids)::uuid[]);

-- name: PresetUserHolders :many
SELECT id, username, COUNT(*) OVER()::int AS total FROM users
WHERE custom_routing_preset_id = @id::uuid AND deleted_at IS NULL ORDER BY username LIMIT 50;

-- name: PresetSquadHolders :many
SELECT id, name, COUNT(*) OVER()::int AS total FROM groups
WHERE custom_routing_preset_id = @id::uuid ORDER BY name LIMIT 50;

-- name: ClearDeletedPresetUsers :exec
UPDATE users SET custom_routing_preset_id = NULL, updated_at = date_trunc('milliseconds',statement_timestamp())
WHERE custom_routing_preset_id = @id::uuid AND deleted_at IS NOT NULL;

-- name: EnsureAllSquad :exec
-- Match the seed and repair only the system row, including a name collision.
INSERT INTO groups (id, name, description, updated_at)
SELECT sqlc.arg(squad_id)::uuid, CASE WHEN EXISTS (SELECT 1 FROM groups WHERE name = 'All')
    THEN 'All (system)' ELSE 'All' END,
    'Default group containing every inbound. Auto-membership for new users.', clock_timestamp()
WHERE NOT EXISTS (SELECT 1 FROM groups WHERE id = sqlc.arg(squad_id)::uuid)
ON CONFLICT (id) DO NOTHING;

-- name: AttachProfileToSquad :exec
INSERT INTO group_profiles (group_id, profile_id)
VALUES (sqlc.arg(squad_id)::uuid, sqlc.arg(profile_id)::uuid)
ON CONFLICT (group_id, profile_id) DO NOTHING;

-- name: PruneHWIDDevices :execrows
DELETE FROM hwid_user_devices WHERE last_seen_at < sqlc.arg(cutoff)::timestamptz;

-- name: SelectErasedUserBatch :many
WITH batch AS MATERIALIZED (
 SELECT u.id FROM users u WHERE u.deleted_at < @cutoff::timestamptz ORDER BY u.deleted_at,u.id LIMIT 500
)
SELECT u.id FROM users u JOIN batch b ON b.id=u.id WHERE u.deleted_at < @cutoff::timestamptz
ORDER BY u.id FOR UPDATE OF u;

-- name: RememberErasedUserSources :exec
INSERT INTO erased_user_sources(source_id_sha256)
SELECT encode(sha256(convert_to(source_id,'UTF8')),'hex') FROM users
WHERE id = ANY(@ids::uuid[]) AND source_id IS NOT NULL
ON CONFLICT (source_id_sha256) DO NOTHING;

-- name: DeleteErasedUserBatch :execrows
DELETE FROM users WHERE id = ANY(@ids::uuid[]) AND deleted_at < @cutoff::timestamptz;
