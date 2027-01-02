-- name: UserDevices :many
SELECT id, user_id, hwid, label, first_seen_at, last_seen_at
FROM hwid_user_devices WHERE user_id = $1 ORDER BY last_seen_at DESC;

-- name: DeleteDevice :execrows
DELETE FROM hwid_user_devices WHERE id = $1;

-- name: DeviceInventory :one
WITH inventory AS (
    SELECT d.id, d.user_id, u.username, d.hwid, d.label, d.client_family,
           d.first_seen_at, d.last_seen_at,
           count(*) OVER (PARTITION BY d.user_id)::int AS used,
           NULLIF(LEAST(COALESCE(u.hwid_device_limit, (
               SELECT max(g.hwid_device_limit) FROM group_members gm
               JOIN groups g ON g.id = gm.group_id
               WHERE gm.user_id = u.id AND g.hwid_device_limit > 0
           ), 0), sqlc.arg(system_max)::int), 0) AS cap
    FROM hwid_user_devices d JOIN users u ON u.id = d.user_id
    WHERE u.deleted_at IS NULL
), filtered AS (
    SELECT * FROM inventory i
    WHERE (NOT sqlc.arg(at_limit_only)::boolean OR i.used >= i.cap)
      AND strpos(lower(concat_ws(' ', i.username, i.label, i.hwid, i.client_family)),
                 lower(sqlc.arg(search)::text)) > 0
), page AS (
    SELECT f.id, f.user_id AS "userId", f.username, f.hwid, f.label, f.client_family AS client,
           to_char(f.first_seen_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.MS"Z"') AS "firstSeenAt",
           to_char(f.last_seen_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.MS"Z"') AS "lastSeenAt",
           f.used, f.cap, f.last_seen_at AS sort_time
    FROM filtered f ORDER BY f.last_seen_at DESC, f.id
    LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int
), matched_users AS (
    SELECT f.user_id, f.used, f.cap, count(*) AS matches
    FROM filtered f GROUP BY f.user_id, f.used, f.cap
)
SELECT COALESCE((SELECT jsonb_agg(to_jsonb(p) - 'sort_time' ORDER BY p.sort_time DESC, p.id) FROM page p), '[]'::jsonb)::jsonb AS devices,
       COALESCE(sum(m.matches), 0)::int AS total, count(*)::int AS users,
       (count(*) FILTER (WHERE m.used >= m.cap))::int AS at_limit,
       ARRAY[count(*) FILTER (WHERE m.used = 1), count(*) FILTER (WHERE m.used = 2),
             count(*) FILTER (WHERE m.used = 3), count(*) FILTER (WHERE m.used = 4),
             count(*) FILTER (WHERE m.used >= 5)]::int[] AS sizes
FROM matched_users m;
