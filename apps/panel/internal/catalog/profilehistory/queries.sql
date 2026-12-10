-- name: ProfileHistoryHead :one
SELECT p.updated_at, COALESCE((SELECT MAX(r.revision) FROM profile_revisions r WHERE r.profile_id=p.id),0)::int AS head
FROM profiles p WHERE p.id = $1;

-- name: PageProfileRevisions :many
SELECT revision,created_at,kind,source,actor_type,actor_name,restored_from
FROM profile_revisions WHERE profile_id=$1 AND (sqlc.narg(before_revision)::int IS NULL OR revision<sqlc.narg(before_revision)::int)
ORDER BY revision DESC LIMIT 31;

-- name: ProfileRevisionDocument :one
SELECT document, protected_version FROM profile_revisions WHERE profile_id=$1 AND revision=$2;


-- name: LockProfileForEdit :one
SELECT id,name,description,engine,awg_protocol,protocol,enabled,config,updated_at,created_at FROM profiles WHERE id=$1 FOR UPDATE;

-- name: ExistingProfileName :one
SELECT EXISTS(SELECT 1 FROM profiles WHERE name=$1 AND id<>$2);

-- name: BoundProfileSockets :many
SELECT id,node_id,port,transport,overrides FROM profile_node_bindings WHERE profile_id=$1 ORDER BY node_id,id FOR UPDATE;

-- name: OtherSocketProfile :one
SELECT p.name FROM profile_node_bindings b JOIN profiles p ON p.id=b.profile_id
WHERE b.node_id=$1 AND b.port=$2 AND b.transport=$3 AND b.profile_id<>$4 LIMIT 1;

-- name: EditProfileTransport :exec
UPDATE profile_node_bindings SET transport=$2,link_changed_at=statement_timestamp() WHERE id=$1;

-- name: ApplyProfileEdit :one
UPDATE profiles SET name = @name,description=sqlc.narg(description),engine=sqlc.narg(engine),
awg_protocol=sqlc.narg(awg_protocol),config = @config,enabled = @enabled,
link_changed_at=CASE WHEN sqlc.arg(link_changed)::boolean THEN statement_timestamp() ELSE link_changed_at END,
updated_at=date_trunc('milliseconds',statement_timestamp()) WHERE id = @id RETURNING updated_at;

-- name: SaveProfileEditRevision :exec
INSERT INTO profile_revisions(profile_id, revision, created_at, kind, source, actor_type, actor_name, restored_from, document, protected_version)
VALUES(@profile_id,@revision,@stamp,@kind,sqlc.narg(source),sqlc.narg(actor_type),sqlc.narg(actor_name),sqlc.narg(restored_from),@document,@protected_version);

-- name: CountProfileBindings :one
SELECT COUNT(*)::int FROM profile_node_bindings WHERE profile_id=$1;
