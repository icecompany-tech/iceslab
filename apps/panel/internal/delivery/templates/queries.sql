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
