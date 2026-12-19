-- name: List :many
SELECT id, name, rules
FROM routing_presets
ORDER BY name;

-- name: HasName :one
SELECT EXISTS(SELECT 1 FROM routing_presets WHERE name = @name AND id IS DISTINCT FROM sqlc.narg(except_id)::uuid)::bool;

-- name: LockPreset :one
SELECT * FROM routing_presets WHERE id = @id FOR UPDATE;

-- name: AddPreset :one
INSERT INTO routing_presets(id,name,rules,created_at,updated_at)
VALUES (gen_random_uuid(),@name,@rules::jsonb,date_trunc('milliseconds',statement_timestamp()),date_trunc('milliseconds',statement_timestamp()))
RETURNING *;

-- name: ChangePreset :one
UPDATE routing_presets SET name=COALESCE(sqlc.narg(name)::text,name),rules=COALESCE(sqlc.narg(rules)::jsonb,rules),
updated_at=date_trunc('milliseconds',statement_timestamp()) WHERE id = @id RETURNING *;

-- name: DropPreset :exec
DELETE FROM routing_presets WHERE id = @id;

-- name: EditableDeviceLists :many
SELECT name,kind FROM geo_sets WHERE name=ANY(@names::text[]) AND rule_name IS NOT NULL;

-- name: VerifiedTags :many
SELECT s.name,v.tags FROM geo_sets s JOIN geo_set_versions v ON v.id=s.current_version_id WHERE s.name=ANY(@names::text[]);
