-- name: MinuteSlots :many
SELECT extract(epoch FROM minute)::bigint AS slot, sum(bytes)::float8 AS bytes
FROM node_minute_traffic WHERE minute >= @since::timestamptz AND minute < @until::timestamptz GROUP BY minute;

-- name: DaySlots :many
WITH recorded AS (
    SELECT node_id, hour, download_bytes, upload_bytes FROM node_usage_history
    WHERE hour >= @since::timestamptz AND hour < @until::timestamptz
)
SELECT extract(epoch FROM (hour AT TIME ZONE 'UTC')::date::timestamp)::bigint AS slot,
       sum(download_bytes::numeric + upload_bytes)::float8 AS bytes,
       (count(*) = 24 * (SELECT count(DISTINCT node_id) FROM recorded))::boolean AS complete
FROM recorded GROUP BY 1;

-- name: PeriodTotals :many
WITH windows AS (
    SELECT unnest(@starts::timestamptz[]) AS since, unnest(@ends::timestamptz[]) AS until,
           unnest(@names::text[]) AS name
)
SELECT w.name::text AS name,
       (coalesce(sum(u.download_bytes), 0)::float8 + coalesce(sum(u.upload_bytes), 0)::float8)::float8 AS bytes
FROM windows w LEFT JOIN node_usage_history u ON u.hour >= w.since AND (w.until = w.since OR u.hour < w.until)
GROUP BY w.name;

-- name: Hours :many
SELECT hour, (sum(download_bytes)::float8 + sum(upload_bytes)::float8)::float8 AS bytes
FROM node_usage_history WHERE hour >= @since::timestamptz GROUP BY hour ORDER BY hour;

-- name: CompletedDays :many
SELECT to_char(date,'YYYY-MM-DD')::text AS date_key, total_bytes, to_users_bytes, from_users_bytes
FROM dashboard_client_traffic_days WHERE date >= sqlc.arg(first_date)::date
AND date < sqlc.arg(last_date)::date ORDER BY date;

-- name: Online :one
SELECT count(*) FILTER (WHERE t.online_at > @cutoff::timestamptz) AS online_now,
       count(*) FILTER (WHERE t.online_at >= @today::timestamptz) AS online_today,
       count(*) FILTER (WHERE t.online_at >= @week::timestamptz) AS online_this_week,
       count(*) FILTER (WHERE t.online_at IS NULL) AS never_online
FROM users u LEFT JOIN user_traffic t ON t.user_id = u.id
WHERE NOT (u.id = ANY(@deleted_ids::uuid[]));

-- name: TodayByNode :many
SELECT node_id, (sum(download_bytes)::float8 + sum(upload_bytes)::float8)::float8 AS bytes
FROM node_usage_history WHERE hour >= @today::timestamptz GROUP BY node_id;

-- name: TopUsers :many
SELECT user_id, (sum(bytes_in)::float8 + sum(bytes_out)::float8)::float8 AS bytes
FROM node_user_usage_history WHERE date = sqlc.arg(day)::date
GROUP BY user_id ORDER BY sum(bytes_in) DESC LIMIT 5;
