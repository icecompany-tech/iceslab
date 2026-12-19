-- name: PruneReceipts :exec
DELETE FROM panel.orphan_reconcile_receipts WHERE day_bucket < @keep_since::bigint;

-- name: ReserveCandidates :many
WITH candidates AS MATERIALIZED (
 SELECT u.id, sha256(uuid_send(u.id) || int8send(@day_bucket::bigint)) AS marker
 FROM users u
 WHERE u.updated_at BETWEEN @earliest::timestamptz AND @latest::timestamptz
 AND (u.status IN ('disabled','expired','limited') OR u.deleted_at IS NOT NULL)
 AND (sqlc.narg(after_id)::uuid IS NULL OR u.id > sqlc.narg(after_id)::uuid)
 ORDER BY u.id LIMIT @page_size::int FOR SHARE OF u
), inserted AS (
 INSERT INTO panel.orphan_reconcile_receipts(day_bucket,subscriber_hash)
 SELECT @day_bucket::bigint, c.marker FROM candidates c ORDER BY c.id
 ON CONFLICT DO NOTHING RETURNING subscriber_hash
)
SELECT c.id, (i.subscriber_hash IS NOT NULL)::boolean AS reserved
FROM candidates c LEFT JOIN inserted i ON i.subscriber_hash = c.marker ORDER BY c.id;

-- name: ReserveCutoverCandidates :many
WITH candidates AS MATERIALIZED (
 SELECT u.id, sha256(uuid_send(u.id)) AS marker
 FROM users u
 WHERE u.id = ANY(sqlc.arg(user_ids)::uuid[])
 AND u.updated_at < now() - interval '24 hours'
 AND (u.status IN ('disabled','expired','limited') OR u.deleted_at IS NOT NULL)
 ORDER BY u.id FOR SHARE OF u
), inserted AS (
 INSERT INTO panel.cutover_reconcile_receipts(cutover_id,subscriber_hash)
 SELECT sqlc.arg(cutover_id)::uuid, c.marker FROM candidates c ORDER BY c.id
 ON CONFLICT DO NOTHING RETURNING subscriber_hash
)
SELECT c.id, (i.subscriber_hash IS NOT NULL)::boolean AS reserved
FROM candidates c LEFT JOIN inserted i ON i.subscriber_hash = c.marker ORDER BY c.id;
