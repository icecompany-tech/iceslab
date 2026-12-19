-- name: APITokenByHash :one
SELECT id, name, scopes, operations, last_used_at, created_by_admin_id
FROM api_tokens
WHERE token_hash = $1;

-- name: TouchAPIToken :exec
UPDATE api_tokens SET last_used_at = $2 WHERE id = $1;

-- name: AdminByID :one
SELECT id, username, role, deleted_at
FROM admin_users
WHERE id = $1;

-- name: OperatorForLogin :one
SELECT id, username, role, password_hash, totp_secret, totp_enabled, totp_last_used_step, created_at, updated_at
FROM admin_users
WHERE username = $1 AND deleted_at IS NULL;

-- name: OperatorProfile :one
SELECT id, username, role, created_at, updated_at
FROM admin_users
WHERE id = $1 AND deleted_at IS NULL;

-- name: OperatorRegistrationOpen :one
SELECT NOT EXISTS (SELECT FROM admin_users WHERE deleted_at IS NULL);

-- name: OperatorPasswordStillCurrent :one
SELECT EXISTS (
    SELECT FROM admin_users
    WHERE id = sqlc.arg(id)::uuid AND deleted_at IS NULL AND NOT totp_enabled
      AND password_hash = sqlc.arg(password_hash)::text AND role = sqlc.arg(role)::text
    FOR UPDATE
);

-- name: ConsumeOperatorTOTP :execrows
UPDATE admin_users
SET totp_last_used_step = sqlc.arg(step)::integer, updated_at = sqlc.arg(updated_at)::timestamptz
WHERE id = sqlc.arg(id)::uuid AND deleted_at IS NULL AND totp_enabled
  AND totp_secret = sqlc.arg(secret)::text AND password_hash = sqlc.arg(password_hash)::text
  AND role = sqlc.arg(role)::text
  AND (totp_last_used_step IS NULL OR totp_last_used_step < sqlc.arg(step)::integer);

-- name: LockOperatorBootstrap :exec
SELECT pg_advisory_xact_lock(91823746::bigint);

-- name: CreateBootstrapOperator :one
INSERT INTO admin_users (id, username, password_hash, role, created_at, updated_at)
VALUES ($1, $2, $3, 'admin', $4, $4)
RETURNING id, username, role, created_at, updated_at;

-- name: OperatorCredentials :one
SELECT id, username, role, password_hash, totp_secret, totp_enabled, totp_last_used_step, created_at, updated_at
FROM admin_users
WHERE id = $1 AND deleted_at IS NULL;

-- name: SetPendingOperatorTOTP :execrows
UPDATE admin_users
SET totp_secret = sqlc.arg(secret)::text, updated_at = sqlc.arg(updated_at)::timestamptz
WHERE id = sqlc.arg(id)::uuid AND deleted_at IS NULL AND NOT totp_enabled
  AND password_hash = sqlc.arg(password_hash)::text
  AND COALESCE(totp_secret, '') = sqlc.arg(prior_secret)::text;

-- name: SetOperatorTOTP :execrows
UPDATE admin_users
SET totp_enabled = sqlc.arg(enabled)::boolean,
    totp_secret = CASE WHEN sqlc.arg(enabled)::boolean THEN totp_secret ELSE NULL END,
    totp_last_used_step = sqlc.arg(step)::integer, updated_at = sqlc.arg(updated_at)::timestamptz
WHERE id = sqlc.arg(id)::uuid AND deleted_at IS NULL
  AND totp_enabled <> sqlc.arg(enabled)::boolean AND totp_secret = sqlc.arg(secret)::text
  AND password_hash = sqlc.arg(password_hash)::text
  AND (totp_last_used_step IS NULL OR totp_last_used_step < sqlc.arg(step)::integer);

-- name: ChangeOperatorPassword :execrows
UPDATE admin_users
SET password_hash = sqlc.arg(new_hash)::text, updated_at = sqlc.arg(updated_at)::timestamptz,
    totp_last_used_step = CASE WHEN totp_enabled THEN sqlc.arg(step)::integer ELSE totp_last_used_step END
WHERE id = sqlc.arg(id)::uuid AND deleted_at IS NULL
  AND password_hash = sqlc.arg(old_hash)::text AND totp_enabled = sqlc.arg(totp_enabled)::boolean
  AND (NOT totp_enabled OR (totp_secret = sqlc.arg(secret)::text
       AND (totp_last_used_step IS NULL OR totp_last_used_step < sqlc.arg(step)::integer)));
