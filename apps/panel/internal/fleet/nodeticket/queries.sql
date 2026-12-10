-- name: InsertBootstrapTicket :exec
INSERT INTO node_bootstrap_tokens (id, node_id, token, expires_at)
VALUES ($1, $2, $3, $4);

-- name: LockBootstrapTicket :one
SELECT t.id, t.node_id, t.expires_at, t.consumed_at, n.deleted_at
FROM node_bootstrap_tokens AS t JOIN nodes AS n ON n.id = t.node_id
WHERE t.token = $1
FOR UPDATE OF t FOR SHARE OF n;

-- name: ConsumeBootstrapTicket :execrows
UPDATE node_bootstrap_tokens
SET consumed_at = sqlc.arg(now_at)::timestamptz
WHERE id = sqlc.arg(id) AND consumed_at IS NULL AND expires_at > sqlc.arg(now_at)::timestamptz;
