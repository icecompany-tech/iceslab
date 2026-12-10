-- name: DeviceCounts :many
WITH per_user AS (
  SELECT d.user_id,count(*) AS n,(u.deleted_at IS NULL AND u.hwid_device_limit>0 AND count(*)>=u.hwid_device_limit) AS capped
  FROM hwid_user_devices d JOIN users u ON u.id=d.user_id GROUP BY d.user_id,u.id
)
SELECT least(n,5)::int AS bucket,count(*) AS users,sum(n)::bigint AS devices,
       count(*) FILTER (WHERE capped) AS capped_users FROM per_user GROUP BY 1;

-- name: LiveNames :many
SELECT id,username,status FROM users WHERE deleted_at IS NULL AND id=ANY(@ids::uuid[]);
