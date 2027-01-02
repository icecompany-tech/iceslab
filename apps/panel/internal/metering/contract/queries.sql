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

-- name: LockMigrationUsageUser :one
SELECT id FROM users
WHERE id = sqlc.arg(user_id)::uuid
  AND source_id = sqlc.arg(source_id)::text
  AND status = 'disabled' AND deleted_at IS NULL
  AND traffic_limit_bytes IS NOT DISTINCT FROM sqlc.narg(limit_bytes)::bigint
  AND traffic_limit_strategy = sqlc.arg(strategy)::text
FOR UPDATE;

-- name: LockMigrationUsage :one
SELECT used_traffic_bytes, lifetime_traffic_bytes, last_traffic_reset_at
FROM user_traffic WHERE user_id = sqlc.arg(user_id)::uuid
FOR NO KEY UPDATE;

-- name: MigrationUsageHasLocalTraffic :one
-- Read after locking the subscriber and traffic rows. A fresh statement
-- snapshot sees a poll that committed while the subscriber lock was pending.
SELECT (
    current_setting('transaction_isolation') <> 'read committed'
    OR EXISTS (
        SELECT FROM user_traffic
        WHERE user_id = sqlc.arg(user_id)::uuid
          AND (online_at IS NOT NULL OR first_connected_at IS NOT NULL OR last_connected_node_id IS NOT NULL)
    )
    OR EXISTS (
        SELECT FROM node_user_usage_history WHERE user_id = sqlc.arg(user_id)::uuid
    )
    OR EXISTS (
        SELECT FROM node_user_traffic_snapshot
        WHERE user_id = sqlc.arg(user_id)::uuid AND (cum_in > 0 OR cum_out > 0)
    )
)::boolean AS blocked;

-- name: InsertMigrationUsage :execrows
INSERT INTO user_traffic (user_id, used_traffic_bytes, lifetime_traffic_bytes, last_traffic_reset_at)
VALUES (sqlc.arg(user_id)::uuid, sqlc.arg(used_bytes)::bigint, sqlc.arg(lifetime_bytes)::bigint, sqlc.narg(last_reset_at)::timestamptz)
ON CONFLICT (user_id) DO NOTHING;

-- name: UpdateMigrationUsage :execrows
UPDATE user_traffic
SET used_traffic_bytes = sqlc.arg(used_bytes)::bigint,
    lifetime_traffic_bytes = sqlc.arg(lifetime_bytes)::bigint,
    last_traffic_reset_at = sqlc.narg(last_reset_at)::timestamptz
WHERE user_id = sqlc.arg(user_id)::uuid;
