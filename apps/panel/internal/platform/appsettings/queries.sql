-- name: SettingValue :many
SELECT value
FROM app_settings
WHERE key = @key;

-- name: PublicSettings :many
SELECT key, value FROM app_settings WHERE is_public;

-- name: AllSettings :many
SELECT key, value FROM app_settings;

-- name: CreateSetting :execrows
INSERT INTO app_settings(key,value,is_public,updated_at)
VALUES(sqlc.arg(key),sqlc.arg(value)::jsonb,sqlc.arg(is_public),date_trunc('milliseconds',statement_timestamp()))
ON CONFLICT(key) DO NOTHING;

-- name: SettingChanged :one
SELECT value IS DISTINCT FROM sqlc.arg(value)::jsonb AS changed
FROM app_settings WHERE key=sqlc.arg(key) FOR UPDATE;

-- name: SaveExistingSetting :exec
UPDATE app_settings SET value=sqlc.arg(value)::jsonb, updated_at=date_trunc('milliseconds',statement_timestamp())
WHERE key=sqlc.arg(key);

-- name: RecipeSources :one
SELECT value
FROM app_settings
WHERE key = 'recipeSources';

-- name: SaveRecipeSources :exec
INSERT INTO app_settings(key, value, is_public, updated_at)
VALUES ('recipeSources', @value::jsonb, false, now())
ON CONFLICT(key) DO UPDATE
SET value = EXCLUDED.value, updated_at = now();
