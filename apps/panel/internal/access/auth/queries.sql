-- name: APITokenByHash :one
SELECT id, name, scopes, last_used_at, created_by_admin_id
FROM api_tokens
WHERE token_hash = $1;

-- name: TouchAPIToken :exec
UPDATE api_tokens SET last_used_at = $2 WHERE id = $1;

-- name: AdminByID :one
SELECT id, role, deleted_at
FROM admin_users
WHERE id = $1;
