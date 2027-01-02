-- name: LiveUsers :many
SELECT id, short_id, username, subscription_token, status, expire_at, sub_revoked_at,
       COALESCE((SELECT ut.used_traffic_bytes FROM user_traffic ut WHERE ut.user_id=users.id), 0)::bigint AS traffic_used_bytes,
       traffic_limit_bytes, traffic_limit_strategy, hwid_device_limit, routing_preset,
       custom_routing_preset_id, enabled_protocols, xray_uuid, hysteria_password,
       naive_password, amneziawg_private_key, amneziawg_public_key,
       COALESCE((SELECT MAX(g.hwid_device_limit)
                 FROM group_members gm JOIN groups g ON g.id = gm.group_id
                 WHERE gm.user_id = users.id AND g.hwid_device_limit > 0), 0)::int AS squad_hwid_limit,
       ARRAY(
         SELECT encode(sha256(convert_to(d.user_id::text, 'UTF8') || decode('00', 'hex') || convert_to(d.hwid, 'UTF8')), 'hex')::text
         FROM hwid_user_devices d
         WHERE d.user_id = users.id
         ORDER BY 1
       )::text[] AS hwid_device_hashes
FROM users
WHERE deleted_at IS NULL AND (sqlc.narg(subscriber_id)::uuid IS NULL OR id = sqlc.narg(subscriber_id)::uuid)
ORDER BY id;

-- name: LockHWIDDevices :exec
-- Same key as the Fastify subscription writer.
SELECT pg_advisory_xact_lock(hashtext(sqlc.arg(user_key)::text));

-- name: LockHWIDSubject :one
SELECT id
FROM users
WHERE id = sqlc.arg(user_id)::uuid AND deleted_at IS NULL
  AND encode(sha256(convert_to(subscription_token, 'UTF8')), 'hex') = sqlc.arg(token_hash)::text
FOR SHARE;

-- name: HWIDPolicy :one
SELECT u.hwid_device_limit,
       (u.status = 'active' AND u.sub_revoked_at IS NULL)::boolean AS subscription_open,
       COALESCE((SELECT MAX(g.hwid_device_limit)
                 FROM group_members gm JOIN groups g ON g.id = gm.group_id
                 WHERE gm.user_id = u.id AND g.hwid_device_limit > 0), 0)::int AS squad_hwid_limit
FROM users u
WHERE u.id = sqlc.arg(user_id)::uuid;

-- name: TouchHWIDDevice :execrows
UPDATE hwid_user_devices
SET last_seen_at = GREATEST(last_seen_at, statement_timestamp()),
    client_family = COALESCE(NULLIF(sqlc.arg(client_family)::text, ''), client_family)
WHERE user_id = sqlc.arg(user_id)::uuid AND hwid = sqlc.arg(hwid)::text;

-- name: CountHWIDDevices :one
SELECT count(*) FROM hwid_user_devices WHERE user_id = sqlc.arg(user_id)::uuid;

-- name: RegisterHWIDDevice :exec
INSERT INTO hwid_user_devices (user_id, hwid, client_family)
VALUES (sqlc.arg(user_id)::uuid, sqlc.arg(hwid)::text, NULLIF(sqlc.arg(client_family)::text, ''));

-- name: Memberships :many
SELECT gm.user_id, gm.group_id
FROM group_members gm
JOIN users u ON u.id = gm.user_id
WHERE u.deleted_at IS NULL AND (sqlc.narg(subscriber_id)::uuid IS NULL OR gm.user_id = sqlc.narg(subscriber_id)::uuid)
ORDER BY gm.user_id, gm.group_id;

-- The roster joins user_traffic, Metering's table, in the read, and only to filter,
-- sort and page on it (users.repository.ts:213-339), which no call through a contract
-- can do without loading every user. The traffic a user shows comes through Metering's
-- contract (03-domain.md, section 6, the narrow exception; owners_test.go, readsDown).

-- name: UserPage :many
SELECT u.id, u.short_id, u.username, u.status, u.expire_at, u.traffic_limit_bytes, u.traffic_limit_strategy,
       u.subscription_token, u.sub_revoked_at, u.hwid_device_limit, u.routing_preset, u.custom_routing_preset_id,
       u.description, u.tag, u.telegram_id, u.email, u.enabled_protocols, u.created_at, u.updated_at
FROM users u
LEFT JOIN user_traffic t ON t.user_id = u.id
WHERE u.deleted_at IS NULL
  AND (sqlc.narg(status)::text IS NULL OR u.status = sqlc.narg(status)::text)
  AND (sqlc.narg(group_id)::uuid IS NULL
       OR EXISTS (SELECT 1 FROM group_members m WHERE m.user_id = u.id AND m.group_id = sqlc.narg(group_id)::uuid))
  AND (sqlc.narg(tag)::text IS NULL OR u.tag = sqlc.narg(tag)::text)
  AND (sqlc.narg(has_tag)::boolean IS NULL OR sqlc.narg(has_tag)::boolean = (u.tag IS NOT NULL))
  AND (sqlc.narg(routing_set)::boolean IS NULL OR sqlc.narg(routing_set)::boolean = (u.routing_preset IS NOT NULL))
  AND (sqlc.narg(routing_preset)::text IS NULL OR u.routing_preset = sqlc.narg(routing_preset)::text)
  AND (sqlc.narg(search)::text IS NULL
       OR u.username ILIKE '%' || sqlc.narg(search)::text || '%'
       OR u.email ILIKE '%' || sqlc.narg(search)::text || '%'
       OR u.tag ILIKE '%' || sqlc.narg(search)::text || '%'
       OR u.short_id ILIKE '%' || sqlc.narg(search)::text || '%'
       OR u.telegram_id = sqlc.narg(search_telegram)::bigint)
  AND (sqlc.narg(online_since)::timestamptz IS NULL OR t.online_at > sqlc.narg(online_since)::timestamptz)
  AND (sqlc.narg(offline_before)::timestamptz IS NULL OR t.online_at <= sqlc.narg(offline_before)::timestamptz)
  AND (NOT sqlc.arg(never_online)::boolean OR t.user_id IS NULL OR t.online_at IS NULL)
  AND (NOT sqlc.arg(no_node)::boolean OR (t.last_connected_node_id IS NULL AND t.online_at IS NULL))
  AND (sqlc.narg(node_id)::uuid IS NULL OR t.last_connected_node_id = sqlc.narg(node_id)::uuid)
  AND (sqlc.narg(used_over)::bigint IS NULL OR t.used_traffic_bytes >= sqlc.narg(used_over)::bigint)
  AND (sqlc.narg(used_under)::bigint IS NULL OR t.used_traffic_bytes <= sqlc.narg(used_under)::bigint)
  AND (sqlc.narg(first_after)::timestamptz IS NULL OR t.first_connected_at >= sqlc.narg(first_after)::timestamptz)
  AND (sqlc.narg(first_before)::timestamptz IS NULL OR t.first_connected_at <= sqlc.narg(first_before)::timestamptz)
  AND (sqlc.narg(expires_after)::timestamptz IS NULL OR u.expire_at >= sqlc.narg(expires_after)::timestamptz)
  AND (sqlc.narg(expires_before)::timestamptz IS NULL OR u.expire_at <= sqlc.narg(expires_before)::timestamptz)
  AND (sqlc.narg(has_expiry)::boolean IS NULL OR sqlc.narg(has_expiry)::boolean = (u.expire_at IS NOT NULL))
  AND (sqlc.narg(limited)::boolean IS NULL OR sqlc.narg(limited)::boolean = (u.traffic_limit_bytes IS NOT NULL))
  AND (sqlc.narg(device_limit)::text IS NULL
       OR (sqlc.narg(device_limit)::text = 'set' AND u.hwid_device_limit >= 1)
       OR (sqlc.narg(device_limit)::text = 'unlimited' AND u.hwid_device_limit = 0)
       OR (sqlc.narg(device_limit)::text = 'unset' AND u.hwid_device_limit IS NULL))
  AND (sqlc.narg(telegram_linked)::boolean IS NULL OR sqlc.narg(telegram_linked)::boolean = (u.telegram_id IS NOT NULL))
  AND (sqlc.narg(email_set)::boolean IS NULL OR sqlc.narg(email_set)::boolean = (u.email IS NOT NULL))
  AND (sqlc.narg(revoked)::boolean IS NULL OR sqlc.narg(revoked)::boolean = (u.sub_revoked_at IS NOT NULL))
  AND (sqlc.narg(created_after)::timestamptz IS NULL OR u.created_at >= sqlc.narg(created_after)::timestamptz)
  AND (sqlc.narg(created_before)::timestamptz IS NULL OR u.created_at <= sqlc.narg(created_before)::timestamptz)
ORDER BY CASE WHEN @sort_key::text = 'username' AND @sort_dir::text = 'asc' THEN u.username END ASC,
         CASE WHEN @sort_key::text = 'username' AND @sort_dir::text = 'desc' THEN u.username END DESC,
         CASE WHEN @sort_key::text = 'createdAt' AND @sort_dir::text = 'asc' THEN u.created_at END ASC,
         CASE WHEN @sort_key::text = 'createdAt' AND @sort_dir::text = 'desc' THEN u.created_at END DESC,
         CASE WHEN @sort_key::text = 'expireAt' AND @sort_dir::text = 'asc' THEN u.expire_at END ASC NULLS LAST,
         CASE WHEN @sort_key::text = 'expireAt' AND @sort_dir::text = 'desc' THEN u.expire_at END DESC NULLS LAST,
         CASE WHEN @sort_key::text = 'traffic' AND @sort_dir::text = 'asc' THEN t.used_traffic_bytes END ASC,
         CASE WHEN @sort_key::text = 'traffic' AND @sort_dir::text = 'desc' THEN t.used_traffic_bytes END DESC,
         CASE WHEN @sort_key::text = 'lifetimeTraffic' AND @sort_dir::text = 'asc' THEN t.lifetime_traffic_bytes END ASC,
         CASE WHEN @sort_key::text = 'lifetimeTraffic' AND @sort_dir::text = 'desc' THEN t.lifetime_traffic_bytes END DESC,
         CASE WHEN @sort_key::text = 'lastOnline' AND @sort_dir::text = 'asc' THEN t.online_at END ASC,
         CASE WHEN @sort_key::text = 'lastOnline' AND @sort_dir::text = 'desc' THEN t.online_at END DESC NULLS LAST,
         CASE WHEN @sort_key::text = 'firstConnected' AND @sort_dir::text = 'asc' THEN t.first_connected_at END ASC,
         CASE WHEN @sort_key::text = 'firstConnected' AND @sort_dir::text = 'desc' THEN t.first_connected_at END DESC,
         u.id ASC
LIMIT @page_limit::int OFFSET @page_offset::bigint;

-- name: UserCount :one
SELECT count(*)::int
FROM users u
LEFT JOIN user_traffic t ON t.user_id = u.id
WHERE u.deleted_at IS NULL
  AND (sqlc.narg(status)::text IS NULL OR u.status = sqlc.narg(status)::text)
  AND (sqlc.narg(group_id)::uuid IS NULL
       OR EXISTS (SELECT 1 FROM group_members m WHERE m.user_id = u.id AND m.group_id = sqlc.narg(group_id)::uuid))
  AND (sqlc.narg(tag)::text IS NULL OR u.tag = sqlc.narg(tag)::text)
  AND (sqlc.narg(has_tag)::boolean IS NULL OR sqlc.narg(has_tag)::boolean = (u.tag IS NOT NULL))
  AND (sqlc.narg(routing_set)::boolean IS NULL OR sqlc.narg(routing_set)::boolean = (u.routing_preset IS NOT NULL))
  AND (sqlc.narg(routing_preset)::text IS NULL OR u.routing_preset = sqlc.narg(routing_preset)::text)
  AND (sqlc.narg(search)::text IS NULL
       OR u.username ILIKE '%' || sqlc.narg(search)::text || '%'
       OR u.email ILIKE '%' || sqlc.narg(search)::text || '%'
       OR u.tag ILIKE '%' || sqlc.narg(search)::text || '%'
       OR u.short_id ILIKE '%' || sqlc.narg(search)::text || '%'
       OR u.telegram_id = sqlc.narg(search_telegram)::bigint)
  AND (sqlc.narg(online_since)::timestamptz IS NULL OR t.online_at > sqlc.narg(online_since)::timestamptz)
  AND (sqlc.narg(offline_before)::timestamptz IS NULL OR t.online_at <= sqlc.narg(offline_before)::timestamptz)
  AND (NOT sqlc.arg(never_online)::boolean OR t.user_id IS NULL OR t.online_at IS NULL)
  AND (NOT sqlc.arg(no_node)::boolean OR (t.last_connected_node_id IS NULL AND t.online_at IS NULL))
  AND (sqlc.narg(node_id)::uuid IS NULL OR t.last_connected_node_id = sqlc.narg(node_id)::uuid)
  AND (sqlc.narg(used_over)::bigint IS NULL OR t.used_traffic_bytes >= sqlc.narg(used_over)::bigint)
  AND (sqlc.narg(used_under)::bigint IS NULL OR t.used_traffic_bytes <= sqlc.narg(used_under)::bigint)
  AND (sqlc.narg(first_after)::timestamptz IS NULL OR t.first_connected_at >= sqlc.narg(first_after)::timestamptz)
  AND (sqlc.narg(first_before)::timestamptz IS NULL OR t.first_connected_at <= sqlc.narg(first_before)::timestamptz)
  AND (sqlc.narg(expires_after)::timestamptz IS NULL OR u.expire_at >= sqlc.narg(expires_after)::timestamptz)
  AND (sqlc.narg(expires_before)::timestamptz IS NULL OR u.expire_at <= sqlc.narg(expires_before)::timestamptz)
  AND (sqlc.narg(has_expiry)::boolean IS NULL OR sqlc.narg(has_expiry)::boolean = (u.expire_at IS NOT NULL))
  AND (sqlc.narg(limited)::boolean IS NULL OR sqlc.narg(limited)::boolean = (u.traffic_limit_bytes IS NOT NULL))
  AND (sqlc.narg(device_limit)::text IS NULL
       OR (sqlc.narg(device_limit)::text = 'set' AND u.hwid_device_limit >= 1)
       OR (sqlc.narg(device_limit)::text = 'unlimited' AND u.hwid_device_limit = 0)
       OR (sqlc.narg(device_limit)::text = 'unset' AND u.hwid_device_limit IS NULL))
  AND (sqlc.narg(telegram_linked)::boolean IS NULL OR sqlc.narg(telegram_linked)::boolean = (u.telegram_id IS NOT NULL))
  AND (sqlc.narg(email_set)::boolean IS NULL OR sqlc.narg(email_set)::boolean = (u.email IS NOT NULL))
  AND (sqlc.narg(revoked)::boolean IS NULL OR sqlc.narg(revoked)::boolean = (u.sub_revoked_at IS NOT NULL))
  AND (sqlc.narg(created_after)::timestamptz IS NULL OR u.created_at >= sqlc.narg(created_after)::timestamptz)
  AND (sqlc.narg(created_before)::timestamptz IS NULL OR u.created_at <= sqlc.narg(created_before)::timestamptz);

-- name: UsersWhere :many
SELECT u.id, u.short_id, u.username, u.status, u.expire_at, u.traffic_limit_bytes, u.traffic_limit_strategy,
       u.subscription_token, u.sub_revoked_at, u.hwid_device_limit, u.routing_preset, u.custom_routing_preset_id,
       u.description, u.tag, u.telegram_id, u.email, u.enabled_protocols, u.created_at, u.updated_at
FROM users u
WHERE u.deleted_at IS NULL
  AND (sqlc.narg(id)::uuid IS NULL OR u.id = sqlc.narg(id)::uuid)
  AND (sqlc.narg(username)::text IS NULL OR u.username = sqlc.narg(username)::text)
  AND (sqlc.narg(token)::text IS NULL OR u.subscription_token = sqlc.narg(token)::text)
  AND (sqlc.narg(email)::text IS NULL OR u.email = sqlc.narg(email)::text)
  AND (sqlc.narg(telegram_id)::bigint IS NULL OR u.telegram_id = sqlc.narg(telegram_id)::bigint)
ORDER BY u.created_at, u.id;

-- name: GroupsOfUsers :many
SELECT user_id, group_id
FROM group_members
WHERE user_id = ANY(@user_ids::uuid[]);

-- name: UserTags :many
SELECT DISTINCT tag::text AS tag
FROM users
WHERE deleted_at IS NULL AND tag IS NOT NULL
ORDER BY tag;

-- name: LockMembershipUser :one
-- Keep updated_at unchanged, as Fastify does for a membership-only edit.
SELECT id FROM users WHERE id = sqlc.arg(user_id) AND deleted_at IS NULL FOR NO KEY UPDATE;

-- name: CountMembershipSquads :one
SELECT count(*) FROM (
    SELECT id FROM groups WHERE id = ANY(sqlc.arg(squad_ids)::uuid[]) ORDER BY id FOR KEY SHARE
) AS membership_squads;

-- name: ClearMembership :exec
DELETE FROM group_members WHERE user_id = sqlc.arg(user_id);

-- name: InsertMembership :exec
INSERT INTO group_members (user_id, group_id)
SELECT sqlc.arg(user_id)::uuid, id FROM unnest(sqlc.arg(squad_ids)::uuid[]) AS squads(id);

-- name: UpdateUserFields :exec
UPDATE users SET
    status = CASE WHEN 'status' = ANY(sqlc.arg(changes)::text[]) THEN sqlc.arg(status) ELSE status END,
    traffic_limit_bytes = CASE WHEN 'trafficLimitBytes' = ANY(sqlc.arg(changes)::text[]) THEN sqlc.narg(traffic_limit_bytes) ELSE traffic_limit_bytes END,
    traffic_limit_strategy = CASE WHEN 'trafficLimitStrategy' = ANY(sqlc.arg(changes)::text[]) THEN sqlc.arg(traffic_limit_strategy) ELSE traffic_limit_strategy END,
    expire_at = CASE WHEN 'expireAt' = ANY(sqlc.arg(changes)::text[]) THEN sqlc.narg(expire_at) ELSE expire_at END,
    hwid_device_limit = CASE WHEN 'hwidDeviceLimit' = ANY(sqlc.arg(changes)::text[]) THEN sqlc.narg(hwid_device_limit) ELSE hwid_device_limit END,
    routing_preset = CASE WHEN 'routingPreset' = ANY(sqlc.arg(changes)::text[]) THEN sqlc.narg(routing_preset) ELSE routing_preset END,
    custom_routing_preset_id = CASE WHEN 'customRoutingPresetId' = ANY(sqlc.arg(changes)::text[]) THEN sqlc.narg(custom_routing_preset_id) ELSE custom_routing_preset_id END,
    description = CASE WHEN 'description' = ANY(sqlc.arg(changes)::text[]) THEN sqlc.narg(description) ELSE description END,
    tag = CASE WHEN 'tag' = ANY(sqlc.arg(changes)::text[]) THEN sqlc.narg(tag) ELSE tag END,
    telegram_id = CASE WHEN 'telegramId' = ANY(sqlc.arg(changes)::text[]) THEN sqlc.narg(telegram_id) ELSE telegram_id END,
    email = CASE WHEN 'email' = ANY(sqlc.arg(changes)::text[]) THEN sqlc.narg(email) ELSE email END,
    enabled_protocols = CASE WHEN 'enabledProtocols' = ANY(sqlc.arg(changes)::text[]) THEN sqlc.arg(enabled_protocols) ELSE enabled_protocols END,
    updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(user_id);

-- name: RevokeUserSubscription :execrows
UPDATE users
SET sub_revoked_at = sqlc.arg(updated_at)::timestamptz,
    updated_at = sqlc.arg(updated_at)::timestamptz
WHERE id = sqlc.arg(user_id)::uuid AND deleted_at IS NULL;

-- name: RotateUserSubscription :execrows
UPDATE users
SET subscription_token = sqlc.arg(subscription_token)::text,
    sub_revoked_at = NULL,
    updated_at = sqlc.arg(updated_at)::timestamptz
WHERE id = sqlc.arg(user_id)::uuid AND deleted_at IS NULL
  AND subscription_token <> sqlc.arg(subscription_token)::text;

-- name: ResumeUserAfterTrafficReset :execrows
UPDATE users
SET status = 'active', updated_at = sqlc.arg(updated_at)::timestamptz
WHERE id = sqlc.arg(user_id)::uuid AND deleted_at IS NULL AND status = 'limited';

-- name: UserCreateConflicts :one
SELECT EXISTS(SELECT 1 FROM users u WHERE u.username = @username AND u.deleted_at IS NULL) AS taken_name,
  EXISTS(SELECT 1 FROM users u WHERE u.subscription_token = sqlc.narg(token)::varchar) AS taken_token,
  EXISTS(SELECT 1 FROM erased_user_sources e WHERE e.source_id_sha256 = sqlc.narg(source_sha)::text) AS erased_source;

-- name: InsertOperatorUser :exec
INSERT INTO users (id,short_id,username,subscription_token,hysteria_password,naive_password,xray_uuid,amneziawg_private_key,
 amneziawg_public_key,traffic_limit_bytes,traffic_limit_strategy,expire_at,source_id,hwid_device_limit,routing_preset,
 custom_routing_preset_id,description,tag,telegram_id,email,enabled_protocols,created_at,updated_at)
VALUES (@id,@short_id,@username,@subscription_token,@hysteria_password,@naive_password,@xray_uuid,@amneziawg_private_key,
 @amneziawg_public_key,@traffic_limit_bytes,@traffic_limit_strategy,@expire_at,@source_id,@hwid_device_limit,@routing_preset,
 @custom_routing_preset_id,@description,@tag,@telegram_id,@email,@enabled_protocols,@created_at,@updated_at);

-- name: UserBeforeLifecycleEdit :one
SELECT username,expire_at FROM users WHERE id=$1 AND deleted_at IS NULL FOR NO KEY UPDATE;

-- name: MarkUserDeleted :exec
UPDATE users SET deleted_at = @at::timestamptz, updated_at = @at::timestamptz WHERE id = @id;

-- name: ReissueUserCredentials :execrows
UPDATE users SET xray_uuid = @xray_uuid,hysteria_password = @hysteria_password,naive_password = @naive_password,
 amneziawg_private_key = @amneziawg_private_key,amneziawg_public_key = @amneziawg_public_key,
 subscription_token = @subscription_token,sub_revoked_at=NULL,updated_at = @updated_at
WHERE id = @id AND subscription_token <> @subscription_token;

-- The expiry rule does not require a traffic row. A quota only applies when one exists.
-- name: LimitCandidates :many
SELECT u.id, u.username,
       (u.expire_at IS NOT NULL AND u.expire_at < @at::timestamptz)::boolean AS expired,
       (t.user_id IS NOT NULL AND u.traffic_limit_bytes IS NOT NULL AND t.used_traffic_bytes >= u.traffic_limit_bytes)::boolean AS traffic
FROM users u LEFT JOIN user_traffic t ON t.user_id=u.id
WHERE u.deleted_at IS NULL AND u.status='active'
  AND ((u.expire_at IS NOT NULL AND u.expire_at < @at::timestamptz)
    OR (t.user_id IS NOT NULL AND u.traffic_limit_bytes IS NOT NULL AND t.used_traffic_bytes >= u.traffic_limit_bytes))
ORDER BY u.id;

-- name: LockLimitUser :one
SELECT username, status, expire_at, traffic_limit_bytes FROM users
WHERE id = @id AND deleted_at IS NULL FOR UPDATE;

-- name: LockLimitTraffic :one
SELECT used_traffic_bytes FROM user_traffic WHERE user_id = @id FOR UPDATE;

-- name: ApplyLimitStatus :execrows
UPDATE users SET status = @status, updated_at = @at::timestamptz
WHERE id = @id AND status='active' AND deleted_at IS NULL;

-- name: NearExpiringUsers :many
SELECT username, expire_at
FROM users
WHERE deleted_at IS NULL AND status='active'
  AND expire_at >= sqlc.arg(from_at)::timestamptz AND expire_at <= sqlc.arg(to_at)::timestamptz
ORDER BY expire_at ASC LIMIT 50;

-- name: NearCapUsers :many
SELECT u.username,
       FLOOR((t.used_traffic_bytes::numeric * 100) / u.traffic_limit_bytes)::int AS percent
FROM users u JOIN user_traffic t ON t.user_id=u.id
WHERE u.deleted_at IS NULL AND u.status='active'
  AND u.traffic_limit_bytes > 0
  AND t.used_traffic_bytes >= FLOOR(u.traffic_limit_bytes * 0.9)
  AND t.used_traffic_bytes < u.traffic_limit_bytes
ORDER BY (t.used_traffic_bytes::numeric / u.traffic_limit_bytes) DESC, u.id
LIMIT 50;

-- name: DisableObservationUser :execrows
UPDATE users
SET status='disabled', updated_at=now()
WHERE id=sqlc.arg(id)::uuid AND status='active';
