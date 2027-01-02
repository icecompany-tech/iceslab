-- name: ListTemplateRows :many
SELECT id,type,name,body,updated_at FROM subscription_templates ORDER BY type,name;

-- name: ListTemplateHeads :many
SELECT DISTINCT ON (template_id) template_id, revision, name, body, is_built_in
FROM subscription_template_revisions ORDER BY template_id, revision DESC;

-- name: ListTemplateCheckBadges :many
SELECT type, body_hash, ok FROM subscription_template_checks;

-- name: ReadTemplateRow :one
SELECT id,type,name,body,updated_at FROM subscription_templates WHERE id=$1;

-- name: LatestTemplateRevision :one
SELECT * FROM subscription_template_revisions WHERE template_id=$1 ORDER BY revision DESC LIMIT 1;

-- name: TemplateRevisionAt :one
SELECT * FROM subscription_template_revisions WHERE template_id=$1 AND revision=$2;

-- name: PageTemplateRevisions :many
SELECT revision,created_at,kind,actor_type,actor_name,restored_from,is_built_in
FROM subscription_template_revisions
WHERE template_id=$1 AND (sqlc.narg(before_revision)::int IS NULL OR revision<sqlc.narg(before_revision)::int)
ORDER BY revision DESC LIMIT 31;

-- name: LockTemplate :exec
SELECT pg_advisory_xact_lock(hashtextextended('subscription-template:' || sqlc.arg(template_key)::text, 0));

-- name: InsertTemplate :one
INSERT INTO subscription_templates(id,type,name,body,updated_at) VALUES($1,$2,$3,$4,date_trunc('milliseconds',statement_timestamp())) RETURNING updated_at;

-- name: ChangeTemplate :one
UPDATE subscription_templates SET name=$2,body=$3,updated_at=date_trunc('milliseconds',statement_timestamp()) WHERE id=$1 RETURNING updated_at;

-- name: DropActiveTemplate :exec
DELETE FROM subscription_templates WHERE id=$1;

-- name: DropTemplateHistory :exec
DELETE FROM subscription_template_revisions WHERE template_id=$1;

-- name: AddTemplateRevision :exec
INSERT INTO subscription_template_revisions(template_id,revision,created_at,kind,actor_type,actor_name,restored_from,name,body,is_built_in)
VALUES(sqlc.arg(template_id),sqlc.arg(revision),COALESCE(sqlc.narg(stamp)::timestamptz,CURRENT_TIMESTAMP),sqlc.arg(kind),
sqlc.narg(actor_type),sqlc.narg(actor_name),sqlc.narg(restored_from),sqlc.arg(name),sqlc.arg(body),sqlc.arg(is_built_in));

-- name: LockTemplateChecks :exec
SELECT pg_advisory_xact_lock(hashtextextended('subscription-template-check:' || sqlc.arg(kind)::text,0));

-- name: PutTemplateCheck :exec
INSERT INTO subscription_template_checks(type,body_hash,ok,checked_at)
VALUES(sqlc.arg(kind),sqlc.arg(digest),sqlc.narg(result)::boolean,sqlc.arg(stamp))
ON CONFLICT(type,body_hash) DO UPDATE SET ok=EXCLUDED.ok,checked_at=EXCLUDED.checked_at
WHERE subscription_template_checks.checked_at <= EXCLUDED.checked_at;

-- name: PruneTemplateChecks :exec
WITH active_hashes AS MATERIALIZED (
 SELECT encode(sha256(convert_to(body,'UTF8')),'hex') AS digest FROM subscription_templates WHERE type=sqlc.arg(kind)
), expired AS (
 SELECT c.body_hash FROM subscription_template_checks c WHERE c.type=sqlc.arg(kind) AND c.body_hash<>sqlc.arg(builtin_digest)
 AND NOT EXISTS(SELECT 1 FROM active_hashes a WHERE a.digest=c.body_hash)
 ORDER BY c.checked_at DESC,c.body_hash OFFSET 64
)
DELETE FROM subscription_template_checks c USING expired e WHERE c.type=sqlc.arg(kind) AND c.body_hash=e.body_hash;
