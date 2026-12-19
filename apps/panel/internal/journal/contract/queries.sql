-- name: AppendAuditEvent :exec
INSERT INTO admin_audit_events
    (at, actor_kind, actor_id, actor_label, action, target_kind, target_id,
     target_label, outcome, refusal, detail, source_network)
VALUES (sqlc.arg(at),sqlc.arg(actor_kind),sqlc.narg(actor_id),sqlc.arg(actor_label),
        sqlc.arg(action),sqlc.arg(target_kind),sqlc.narg(target_id),sqlc.arg(target_label),
        sqlc.arg(outcome),sqlc.narg(refusal),sqlc.narg(detail)::jsonb,sqlc.narg(source_network));

-- name: SummarizeLoginRefusals :exec
INSERT INTO admin_audit_events
    (at,actor_kind,actor_label,action,target_kind,target_label,outcome,detail,source_network)
VALUES (sqlc.arg(at),'anonymous','anonymous','auth.login','admin',sqlc.arg(target_label),'refused',
        sqlc.arg(detail)::jsonb,sqlc.narg(source_network))
ON CONFLICT (action, target_label, (detail ->> 'windowStart')) WHERE detail ? 'suppressed'
DO UPDATE SET detail = jsonb_set(admin_audit_events.detail, '{suppressed}',
    to_jsonb(GREATEST((admin_audit_events.detail ->> 'suppressed')::bigint,
                      (EXCLUDED.detail ->> 'suppressed')::bigint)));

-- name: LastSuccessfulLogin :one
SELECT at FROM admin_audit_events
WHERE action='auth.login' AND outcome='ok' AND actor_kind='admin' AND target_kind='admin'
  AND actor_id=sqlc.arg(admin_id)::uuid AND target_id=sqlc.arg(admin_id)::uuid
ORDER BY at DESC LIMIT 1;

-- name: PruneAdminAudit :execrows
DELETE FROM admin_audit_events WHERE at < sqlc.arg(cutoff)::timestamptz;
