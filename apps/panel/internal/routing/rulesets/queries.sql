-- name: ListRuleSets :many
SELECT id, COALESCE(rule_name, '')::text AS rule_name, kind, source_type, rule_entries, url,
       COALESCE(refresh_hours, 24)::int AS refresh_hours, checked_at, error, rule_revision
FROM geo_sets
WHERE rule_name IS NOT NULL
ORDER BY geo_sets.rule_name, id;

-- name: GetRuleSet :one
SELECT id, COALESCE(rule_name, '')::text AS rule_name, kind, source_type, rule_entries, url,
       COALESCE(refresh_hours, 24)::int AS refresh_hours, checked_at, error, rule_revision
FROM geo_sets
WHERE rule_name IS NOT NULL AND id = @id;

-- name: CreateRuleSet :exec
INSERT INTO geo_sets (id, name, kind, source_type, rule_name, rule_entries, url,
                      refresh_hours, rule_revision, status, updated_at)
VALUES (@id, @name, @kind, @source_type, @display_name::text, @rule_entries, sqlc.narg(url),
        @hours::int, 1, 'verified', now());

-- name: UpdateRuleSet :execrows
UPDATE geo_sets SET rule_name = @display_name::text, rule_entries = @rule_entries, url = sqlc.narg(url),
    refresh_hours = @hours::int, rule_revision = rule_revision + 1, updated_at = now()
WHERE id = @id AND rule_name IS NOT NULL AND rule_revision = @rule_revision;

-- name: DeleteRuleSet :execrows
DELETE FROM geo_sets WHERE id = @id AND rule_name IS NOT NULL;

-- name: MarkRuleSetChecking :execrows
UPDATE geo_sets SET status = 'checking', updated_at = now()
WHERE id = @id AND rule_name IS NOT NULL;
