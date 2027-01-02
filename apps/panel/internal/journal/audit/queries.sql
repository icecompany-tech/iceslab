-- name: AuditEvents :many
SELECT e.id, e.at, e.actor_kind, e.actor_id, e.actor_label, e.action,
       e.target_kind, e.target_id, e.target_label, e.outcome, e.refusal, e.detail, e.source_network
FROM admin_audit_events e
WHERE (sqlc.arg(action)::text = '' OR
       CASE WHEN right(sqlc.arg(action)::text,1) = '.'
            THEN starts_with(e.action,sqlc.arg(action)::text) ELSE e.action = sqlc.arg(action)::text END)
  AND (sqlc.arg(outcome)::text = '' OR e.outcome = sqlc.arg(outcome)::text)
  AND (sqlc.narg(actor_id)::uuid IS NULL OR e.actor_id = sqlc.narg(actor_id)::uuid)
  AND ((sqlc.arg(target_kind)::text = '' OR e.target_kind = sqlc.arg(target_kind)::text)
       AND (sqlc.narg(target_id)::uuid IS NULL OR e.target_id = sqlc.narg(target_id)::uuid)
       OR (sqlc.arg(target_kind)::text IN ('','user') AND sqlc.narg(target_id)::uuid IS NOT NULL
           AND e.action = 'users.bulk' AND e.detail @> sqlc.arg(bulk_match)::jsonb))
  AND (sqlc.arg(search)::text = '' OR e.actor_label ILIKE '%' || sqlc.arg(search)::text || '%'
       OR e.target_label ILIKE '%' || sqlc.arg(search)::text || '%')
  AND (sqlc.narg(from_at)::timestamptz IS NULL OR e.at >= sqlc.narg(from_at)::timestamptz)
  AND (sqlc.narg(to_at)::timestamptz IS NULL OR e.at < sqlc.narg(to_at)::timestamptz)
  AND (sqlc.narg(cursor_at)::timestamptz IS NULL OR (e.at,e.id) < (sqlc.narg(cursor_at)::timestamptz,sqlc.arg(cursor_id)::bigint))
ORDER BY e.at DESC,e.id DESC LIMIT sqlc.arg(row_limit)::int;
