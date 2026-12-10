-- name: ListRules :many
SELECT * FROM subscription_response_rules ORDER BY priority, created_at, id;

-- name: LockRule :one
SELECT * FROM subscription_response_rules WHERE id = @id FOR UPDATE;

-- name: CreateRule :one
INSERT INTO subscription_response_rules(id, name, ua_pattern, format, priority, enabled, template_name, created_at, updated_at)
VALUES (gen_random_uuid(), @name, @ua_pattern, @format, @priority, @enabled, sqlc.narg(template_name),
        date_trunc('milliseconds', statement_timestamp()), date_trunc('milliseconds', statement_timestamp()))
RETURNING *;

-- name: UpdateRule :one
UPDATE subscription_response_rules
SET name = COALESCE(sqlc.narg(name)::varchar, name),
    ua_pattern = COALESCE(sqlc.narg(ua_pattern)::text, ua_pattern),
    format = COALESCE(sqlc.narg(format)::varchar, format),
    priority = COALESCE(sqlc.narg(priority)::int, priority),
    enabled = COALESCE(sqlc.narg(enabled)::boolean, enabled),
    template_name = CASE WHEN @change_template::boolean THEN sqlc.narg(template_name)::varchar ELSE template_name END,
    updated_at = date_trunc('milliseconds', statement_timestamp())
WHERE id = @id
RETURNING *;

-- name: DeleteRule :one
DELETE FROM subscription_response_rules WHERE id = @id RETURNING id;

-- name: HasTemplate :one
SELECT EXISTS(SELECT FROM subscription_templates WHERE type = @type AND name = @name);

-- name: LockOrder :exec
LOCK TABLE subscription_response_rules IN SHARE ROW EXCLUSIVE MODE;

-- name: LockForRuleEdit :exec
LOCK TABLE subscription_response_rules IN ROW EXCLUSIVE MODE;

-- name: ApplyOrder :exec
UPDATE subscription_response_rules AS r
SET priority = desired.priority, updated_at = CURRENT_TIMESTAMP
FROM (SELECT unnest(@ids::uuid[]) AS id, unnest(@priorities::int[]) AS priority) AS desired
WHERE r.id = desired.id AND r.priority <> desired.priority;
