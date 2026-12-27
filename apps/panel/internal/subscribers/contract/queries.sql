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

-- name: MembershipUser :one
SELECT u.id,u.short_id,u.username,u.hysteria_password,u.naive_password,u.xray_uuid,u.amneziawg_public_key,u.expire_at,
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

-- name: TryMembershipWrite :one
SELECT pg_try_advisory_xact_lock(hashtextextended(sqlc.arg(lock_name)::text, 0))::boolean;

-- name: LockMembership :exec
SELECT pg_advisory_xact_lock(hashtextextended(sqlc.arg(lock_name)::text, 0));

-- name: LockAWGPeerPool :exec
SELECT pg_advisory_xact_lock(hashtextextended('iceslab.awg-pool:' || sqlc.arg(profile_id)::uuid::text, 0));

-- name: TryLockAWGDeviceAccessProducts :one
-- Use the same advisory key as productaccess.Lock. Readers can share it.
SELECT pg_try_advisory_xact_lock_shared(hashtextextended('iceslab.product-access', 0))::boolean;
-- name: LockAWGDeviceAccessUser :one
-- Exclude account edits and new FK references for this owner.
SELECT id FROM users WHERE id = sqlc.arg(user_id)::uuid AND deleted_at IS NULL
FOR UPDATE NOWAIT;

-- name: LockAWGDeviceAccessGroups :many
-- FOR UPDATE conflicts with the FK key-share lock on new squad grants.
SELECT g.id
FROM groups g JOIN group_members m ON m.group_id = g.id
WHERE m.user_id = sqlc.arg(user_id)::uuid
ORDER BY g.id FOR UPDATE OF g NOWAIT;

-- name: LockAWGDeviceAccessGrants :one
-- Parent locks fence inserts. Take locks on existing rows as well because
-- a direct delete of a child need not take a lock on its parent.
WITH memberships AS MATERIALIZED (
    SELECT m.group_id FROM group_members m WHERE m.user_id = sqlc.arg(user_id)::uuid
    ORDER BY m.group_id FOR SHARE NOWAIT
),
profiles AS MATERIALIZED (
    SELECT gp.group_id FROM group_profiles gp
    WHERE gp.group_id = ANY(sqlc.arg(group_ids)::uuid[]) AND gp.profile_id = sqlc.arg(profile_id)::uuid
    ORDER BY gp.group_id FOR SHARE NOWAIT
),
hosts AS MATERIALIZED (
    SELECT gh.host_id FROM group_hosts gh WHERE gh.group_id = ANY(sqlc.arg(group_ids)::uuid[])
    ORDER BY gh.group_id, gh.host_id FOR SHARE NOWAIT
),
disabled_cascades AS MATERIALIZED (
    SELECT off.cascade_id FROM group_cascades_off off WHERE off.group_id = ANY(sqlc.arg(group_ids)::uuid[])
    ORDER BY off.group_id, off.cascade_id FOR SHARE NOWAIT
),
traffic AS MATERIALIZED (
    SELECT t.user_id FROM user_traffic t WHERE t.user_id = sqlc.arg(user_id)::uuid
    FOR SHARE NOWAIT
)
SELECT ((SELECT count(*) FROM memberships) + (SELECT count(*) FROM profiles) +
        (SELECT count(*) FROM hosts) + (SELECT count(*) FROM disabled_cascades) +
        (SELECT count(*) FROM traffic))::bigint;

-- name: LockAWGDeviceAccessNode :one
-- Also fences insertion of a competing binding or cascade entry on this node.
SELECT id FROM nodes WHERE id = sqlc.arg(node_id)::uuid AND deleted_at IS NULL
FOR UPDATE NOWAIT;

-- name: LockAWGDeviceAccessProfiles :many
-- Read the competing profiles after locking the node's bindings, so an
-- in-flight reassignment cannot leave a newly referenced profile unlocked.
SELECT p.id FROM profiles p
WHERE EXISTS (
    SELECT 1 FROM profile_node_bindings b WHERE b.node_id = sqlc.arg(node_id)::uuid AND b.profile_id = p.id
)
ORDER BY p.id FOR SHARE NOWAIT;

-- name: LockAWGDeviceAccessBinding :one
-- Fence changes to the target, new hosts on it, and new bindings of the
-- selected profile on other nodes.
SELECT b.id FROM profile_node_bindings b JOIN profiles p ON p.id = b.profile_id
WHERE b.id = sqlc.arg(binding_id)::uuid AND b.profile_id = sqlc.arg(profile_id)::uuid
  AND b.node_id = sqlc.arg(node_id)::uuid
FOR UPDATE OF b, p NOWAIT;

-- name: LockAWGDeviceAccessTopology :one
-- All bindings on the selected node can affect ranking or socket identity.
-- All bindings of the selected profile can affect subnet consistency.
WITH bindings AS MATERIALIZED (
    SELECT b.id FROM profile_node_bindings b
    WHERE b.node_id = sqlc.arg(node_id)::uuid OR b.profile_id = sqlc.arg(profile_id)::uuid
    ORDER BY b.id FOR SHARE NOWAIT
),
hosts AS MATERIALIZED (
    SELECT h.id FROM hosts h WHERE h.binding_id = sqlc.arg(binding_id)::uuid
    ORDER BY h.id FOR SHARE NOWAIT
),
entries AS MATERIALIZED (
    SELECT m.position_id FROM cascade_position_nodes m
    JOIN cascade_positions p ON p.id = m.position_id
    JOIN cascades c ON c.id = p.cascade_id
    WHERE m.node_id = sqlc.arg(node_id)::uuid
    ORDER BY m.position_id FOR SHARE OF m, p, c NOWAIT
)
SELECT ((SELECT count(*) FROM bindings) + (SELECT count(*) FROM hosts) +
        (SELECT count(*) FROM entries))::bigint;

-- name: AWGPeerIP :one
SELECT ip FROM amneziawg_peers
WHERE profile_id = sqlc.arg(profile_id) AND user_id = sqlc.arg(user_id);

-- name: LockAWGDeviceProfileSubnet :one
-- Binding writes take a profile row lock. Lock exclusively so a new
-- binding cannot change the effective pools while the reservation is made.
SELECT coalesce(config ->> 'subnet', sqlc.arg(default_subnet)::text)::text AS subnet
FROM profiles
WHERE id = sqlc.arg(profile_id) AND protocol = 'amneziawg' AND enabled
FOR UPDATE;

-- name: AWGDeviceBindingSubnets :many
SELECT coalesce(
    CASE WHEN jsonb_typeof(b.overrides) = 'object' AND b.overrides ? 'subnet'
         THEN b.overrides ->> 'subnet' ELSE p.config ->> 'subnet' END, '')::text AS subnet
FROM profile_node_bindings b JOIN profiles p ON p.id = b.profile_id
WHERE b.profile_id = sqlc.arg(profile_id) AND b.enabled
ORDER BY b.id;
-- name: LockAWGDeviceOwner :one
-- Storage validates identity, not entitlement. Lock against deletion and
-- credential changes while reserving a device.
SELECT id FROM users WHERE id = sqlc.arg(owner_id) AND deleted_at IS NULL FOR SHARE;

-- name: LockAWGDeviceOwnerIdentity :one
-- Match the full identity before locking the row against relinking or deletion.
SELECT id FROM users
WHERE id = sqlc.arg(owner_id)::uuid
  AND telegram_id = sqlc.arg(telegram_id)::bigint
  AND deleted_at IS NULL
FOR SHARE NOWAIT;

-- name: AWGDeviceLegacyConflict :one
SELECT (EXISTS (SELECT 1 FROM amneziawg_peers
                WHERE profile_id = sqlc.arg(profile_id) AND ip = sqlc.arg(peer_ip)::text)
        OR EXISTS (SELECT 1 FROM users WHERE amneziawg_public_key = sqlc.arg(public_key)::text))::boolean;

-- name: TryAllocateAWGPeer :one
WITH occupied AS (
    SELECT p.ip::text AS ip FROM amneziawg_peers p WHERE p.profile_id = sqlc.arg(profile_id)::uuid
    UNION ALL
    SELECT host(d.peer_ip) AS ip FROM panel.awg_devices d WHERE d.profile_id = sqlc.arg(profile_id)::uuid
),
free AS (
    SELECT host((sqlc.arg(first_ip)::text::inet) + candidate) AS ip
    FROM generate_series(
        0::bigint,
        least(
            sqlc.arg(last_ip)::text::inet - sqlc.arg(first_ip)::text::inet,
            (SELECT count(*) FROM occupied)
        )
    ) AS candidate
    WHERE NOT EXISTS (
        SELECT 1 FROM occupied p
        WHERE p.ip = host((sqlc.arg(first_ip)::text::inet) + candidate)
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

-- name: FindAWGDeviceFreeIP :one
-- The caller holds LockAWGPeerPool in the reservation transaction.
WITH occupied AS MATERIALIZED (
    SELECT p.ip::text AS ip FROM amneziawg_peers p WHERE p.profile_id = sqlc.arg(profile_id)::uuid
    UNION ALL
    SELECT host(d.peer_ip) AS ip FROM panel.awg_devices d WHERE d.profile_id = sqlc.arg(profile_id)::uuid
    UNION ALL
    SELECT host(sqlc.arg(gateway)::text::inet) AS ip
)
SELECT host(sqlc.arg(first_ip)::text::inet + candidate)::text AS ip
FROM generate_series(
    0::bigint,
    least(
        sqlc.arg(last_ip)::text::inet - sqlc.arg(first_ip)::text::inet,
        (SELECT count(*) FROM occupied)
    )
) AS candidate
WHERE NOT EXISTS (
    SELECT 1 FROM occupied p
    WHERE p.ip = host(sqlc.arg(first_ip)::text::inet + candidate)
)
ORDER BY candidate
LIMIT 1;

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
