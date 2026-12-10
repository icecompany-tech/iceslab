-- name: Policy :many
SELECT value,updated_at FROM app_settings WHERE key = @key;

-- name: CreatePolicy :exec
INSERT INTO app_settings(key,value,is_public,updated_at)
VALUES (@key,@value::jsonb,false,statement_timestamp()) ON CONFLICT(key) DO NOTHING;

-- name: LockPolicy :one
SELECT value FROM app_settings WHERE key = @key FOR UPDATE;

-- name: UpdatePolicy :exec
UPDATE app_settings SET value = @value::jsonb,updated_at=date_trunc('milliseconds',statement_timestamp()) WHERE key = @key;
