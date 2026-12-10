-- name: BeginWindow :execrows
INSERT INTO panel.traffic_reset_windows(strategy,slot)
VALUES (@strategy::text,sqlc.arg(slot)::timestamptz) ON CONFLICT (strategy) DO NOTHING;

-- name: ReadWindow :one
SELECT slot,last_user_id,completed FROM panel.traffic_reset_windows
WHERE strategy = @strategy::text FOR UPDATE;

-- name: SaveWindow :exec
UPDATE panel.traffic_reset_windows SET slot = sqlc.arg(slot)::timestamptz,
 last_user_id=sqlc.narg(last_id)::uuid, completed = @complete::bool WHERE strategy = @strategy::text;

-- name: Candidates :many
SELECT u.id FROM users u
WHERE u.traffic_limit_strategy = @strategy AND u.deleted_at IS NULL AND u.created_at <= sqlc.arg(slot)::timestamptz
 AND (u.traffic_limit_strategy <> 'rolling' OR NOT EXISTS (SELECT 1 FROM user_traffic t WHERE t.user_id=u.id
   AND t.last_traffic_reset_at >= sqlc.arg(slot)::timestamptz - interval '720 hours'))
 AND (sqlc.narg(after_id)::uuid IS NULL OR u.id > sqlc.narg(after_id)::uuid)
ORDER BY u.id LIMIT @page_size::int;

-- name: LockCandidate :one
SELECT username,status FROM users WHERE id = @id::uuid AND traffic_limit_strategy = @strategy AND deleted_at IS NULL
FOR UPDATE;

-- name: ResumeLimited :execrows
UPDATE users SET status='active',updated_at = @at::timestamptz
WHERE id = @id::uuid AND status='limited' AND deleted_at IS NULL;
