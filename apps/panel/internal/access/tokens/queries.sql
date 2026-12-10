-- name: PublicTokens :many
SELECT id, name, scopes, operations, revision, last_used_at, created_at
FROM api_tokens
WHERE sqlc.narg(id)::uuid IS NULL OR id = sqlc.narg(id)::uuid
ORDER BY created_at DESC;

-- name: LockTokenName :exec
SELECT pg_advisory_xact_lock(1379012, hashtext(sqlc.arg(name)::text));

-- name: TokenNameTaken :one
SELECT EXISTS(SELECT FROM api_tokens WHERE name = sqlc.arg(name)::text AND (sqlc.narg(except_id)::uuid IS NULL OR id <> sqlc.narg(except_id)::uuid));

-- name: CreateToken :exec
INSERT INTO api_tokens(id, name, token_hash, scopes, operations, created_by_admin_id)
VALUES (sqlc.arg(id), sqlc.arg(name), sqlc.arg(token_hash), sqlc.arg(scopes), sqlc.narg(operations), sqlc.arg(admin_id)::uuid);

-- name: UpdateToken :execrows
UPDATE api_tokens SET
	name = COALESCE(sqlc.narg(name)::text, name),
	scopes = COALESCE(sqlc.narg(scopes)::jsonb, scopes),
	operations = CASE WHEN sqlc.arg(set_operations)::boolean THEN sqlc.narg(operations)::jsonb ELSE operations END,
	revision = revision + 1
WHERE id = sqlc.arg(id) AND revision = sqlc.arg(revision);

-- name: DeleteToken :one
DELETE FROM api_tokens WHERE id = $1 RETURNING id, name, scopes;
