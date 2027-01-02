-- name: List :many
SELECT id, name, type, country_code, config, created_at, updated_at
FROM named_outbounds
ORDER BY name;

-- name: ByID :one
SELECT id, name, type, country_code, config, created_at, updated_at
FROM named_outbounds
WHERE id = $1;

-- name: HasName :one
SELECT EXISTS(SELECT 1 FROM named_outbounds WHERE name = @name AND id IS DISTINCT FROM sqlc.narg(except_id)::uuid)::bool;

-- name: LockOutbound :one
SELECT * FROM named_outbounds WHERE id = @id FOR UPDATE;

-- name: AddOutbound :one
INSERT INTO named_outbounds(id,name,type,country_code,config,created_at,updated_at)
VALUES (gen_random_uuid(),@name,@type,sqlc.narg(country_code),@config::jsonb,
date_trunc('milliseconds',statement_timestamp()),date_trunc('milliseconds',statement_timestamp())) RETURNING *;

-- name: ChangeOutbound :one
UPDATE named_outbounds SET name=COALESCE(sqlc.narg(name)::text,name), type=COALESCE(sqlc.narg(type)::text,type),
config=COALESCE(sqlc.narg(config)::jsonb,config),
country_code=CASE WHEN @set_country::bool THEN sqlc.narg(country_code)::char(2) ELSE country_code END,
updated_at=date_trunc('milliseconds',statement_timestamp()) WHERE id = @id RETURNING *;

-- name: DropOutbound :exec
DELETE FROM named_outbounds WHERE id = @id;
