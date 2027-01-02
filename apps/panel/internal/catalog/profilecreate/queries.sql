-- name: ProfileNameTaken :one
SELECT EXISTS (SELECT 1 FROM profiles WHERE name = @name);

-- name: InsertProfile :one
INSERT INTO profiles (name, protocol, engine, awg_protocol, description, config, enabled)
VALUES (@name, @protocol, sqlc.narg(engine), sqlc.narg(awg_protocol), sqlc.narg(description), @config, @enabled)
RETURNING id, created_at, updated_at;

-- name: InsertCreatedRevision :exec
INSERT INTO profile_revisions
(profile_id, revision, created_at, kind, actor_type, actor_name, source, document, protected_version)
VALUES (@profile_id, 1, @created_at, 'created', sqlc.narg(actor_type), sqlc.narg(actor_name), sqlc.narg(source), @document, 1);

-- name: LockProfile :one
SELECT id FROM profiles WHERE id = @id FOR UPDATE;

-- name: ProfileBindingNodes :many
SELECT DISTINCT node_id
FROM profile_node_bindings
WHERE profile_id = @profile_id
ORDER BY node_id;

-- name: DeleteProfile :execrows
DELETE FROM profiles WHERE id = @id;
