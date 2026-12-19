-- name: UsageDays :many
SELECT date::text AS day, node_id, bytes_in, bytes_out
FROM node_user_usage_history
WHERE user_id = @user_id AND date >= sqlc.arg(start_day)::text::date AND date <= sqlc.arg(end_day)::text::date
ORDER BY date;

-- name: TrafficOf :many
SELECT user_id, used_traffic_bytes, lifetime_traffic_bytes, last_traffic_reset_at, online_at, first_connected_at,
       last_connected_node_id
FROM user_traffic
WHERE user_id = ANY(@user_ids::uuid[]);

-- name: EnsureTrafficRow :exec
INSERT INTO user_traffic (user_id)
VALUES (sqlc.arg(user_id)::uuid)
ON CONFLICT (user_id) DO NOTHING;

-- name: LockTrafficUsedBytes :one
SELECT used_traffic_bytes
FROM user_traffic
WHERE user_id = sqlc.arg(user_id)::uuid
FOR NO KEY UPDATE;

-- name: ClearTrafficUsage :exec
UPDATE user_traffic
SET used_traffic_bytes = 0, last_traffic_reset_at = sqlc.arg(reset_at)::timestamptz
WHERE user_id = sqlc.arg(user_id)::uuid;

-- name: PruneMinuteTraffic :execrows
DELETE FROM node_minute_traffic WHERE minute < sqlc.arg(cutoff)::timestamptz;

-- name: PruneNodeUserUsage :execrows
DELETE FROM node_user_usage_history WHERE date < (sqlc.arg(cutoff)::timestamptz AT TIME ZONE 'UTC')::date;

-- name: PruneNodeUsage :execrows
DELETE FROM node_usage_history WHERE hour < sqlc.arg(cutoff)::timestamptz;

-- name: ForgetErasedUserSnapshots :exec
DELETE FROM node_user_traffic_snapshot WHERE user_id = ANY(@ids::uuid[]);
