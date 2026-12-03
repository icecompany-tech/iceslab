-- name: LiveUsers :many
SELECT id, short_id, username, subscription_token, status, expire_at, sub_revoked_at,
       traffic_limit_bytes, traffic_limit_strategy, hwid_device_limit, routing_preset,
       custom_routing_preset_id, enabled_protocols, xray_uuid, hysteria_password,
       naive_password, amneziawg_private_key, amneziawg_public_key
FROM users
WHERE deleted_at IS NULL
ORDER BY id;

-- name: Memberships :many
SELECT gm.user_id, gm.group_id
FROM group_members gm
JOIN users u ON u.id = gm.user_id
WHERE u.deleted_at IS NULL
ORDER BY gm.user_id, gm.group_id;
