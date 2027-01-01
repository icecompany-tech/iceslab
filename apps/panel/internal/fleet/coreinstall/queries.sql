-- name: ListNode :many
SELECT i.id,i.node_id,i.engine,i.intent,i.expires_at,i.status,i.accepted,i.reachable,
       i.version,i.tools_version,i.code,n.name,n.address,n.status,i.created_at,i.updated_at
FROM node_core_installations i
JOIN nodes n ON n.id=i.node_id
WHERE i.node_id=sqlc.arg(node_id)::uuid AND n.deleted_at IS NULL
ORDER BY i.created_at DESC,i.id DESC LIMIT sqlc.arg(row_limit)::int;

-- name: Get :one
SELECT i.id,i.node_id,i.engine,i.intent,i.expires_at,i.status,i.accepted,i.reachable,
       i.version,i.tools_version,i.code,n.name,n.address,n.status,i.created_at,i.updated_at
FROM node_core_installations i
JOIN nodes n ON n.id=i.node_id
WHERE i.id=sqlc.arg(installation_id)::uuid AND i.node_id=sqlc.arg(node_id)::uuid AND n.deleted_at IS NULL;

-- name: ListActive :many
SELECT i.id,i.node_id,i.engine,i.intent,i.ticket,i.expires_at,i.status,i.accepted,i.reachable,
       i.version,i.tools_version,i.code,n.name,n.address,n.status,i.created_at,i.updated_at
FROM node_core_installations i
JOIN nodes n ON n.id=i.node_id
WHERE i.status IN ('queued','running') AND n.deleted_at IS NULL
ORDER BY i.updated_at ASC,i.id ASC LIMIT sqlc.arg(row_limit)::int;

-- name: ApplyPatch :one
UPDATE node_core_installations
SET status = CASE WHEN @status_set::boolean THEN @new_status::text ELSE status END,
    accepted = CASE WHEN @accepted_set::boolean THEN @new_accepted::boolean ELSE accepted END,
    reachable = CASE WHEN @reachable_set::boolean THEN @new_reachable::boolean ELSE reachable END,
    version = CASE WHEN @version_set::boolean THEN sqlc.narg(new_version)::text ELSE version END,
    tools_version = CASE WHEN @tools_version_set::boolean THEN sqlc.narg(new_tools_version)::text ELSE tools_version END,
    code = CASE WHEN @code_set::boolean THEN sqlc.narg(new_code)::text ELSE code END,
    updated_at = now()
WHERE id=sqlc.arg(installation_id)::uuid AND status=sqlc.arg(expected_status)::text AND accepted=sqlc.arg(expected_accepted)::boolean
RETURNING id;

-- name: FindRequest :one
SELECT id,node_id,operator_id,engine,status,
       (intent=sqlc.arg(intent)::jsonb)::boolean AS intent_matches
FROM node_core_installations WHERE id=sqlc.arg(request_id)::uuid;

-- name: EnsureNodeAvailable :one
SELECT EXISTS(SELECT 1 FROM node_core_installations
WHERE node_id=sqlc.arg(node_id)::uuid AND status IN ('queued','running'));

-- name: ExistingTicket :one
SELECT ticket,expires_at FROM node_core_installations WHERE id=sqlc.arg(installation_id)::uuid;

-- name: InsertInstallation :exec
INSERT INTO node_core_installations(id,node_id,operator_id,engine,intent,ticket,expires_at,status,accepted)
VALUES (@id,@node_id,@operator_id,@engine,@intent,@ticket,@expires_at,'queued',false);
