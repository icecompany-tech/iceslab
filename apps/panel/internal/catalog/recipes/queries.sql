-- name: ListMine :many
SELECT id, recipe, source_url, created_at, updated_at
FROM operator_recipes ORDER BY id;

-- name: DeleteMine :execrows
DELETE FROM operator_recipes WHERE id = @id;

-- name: Hidden :many
SELECT id FROM recipe_hidden ORDER BY id;

-- name: ClearHidden :exec
DELETE FROM recipe_hidden;

-- name: InsertHidden :exec
INSERT INTO recipe_hidden (id) VALUES (@id) ON CONFLICT DO NOTHING;
