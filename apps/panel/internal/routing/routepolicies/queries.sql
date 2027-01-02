-- name: List :many
SELECT id, name, ordinal, direct_domains, block_domains
FROM route_policies
ORDER BY ordinal;

-- name: Clash :many
SELECT name,ordinal FROM route_policies WHERE name = @name OR ordinal=sqlc.narg(ordinal)::integer LIMIT 1;

-- name: FreeOrdinal :many
SELECT n::int AS ordinal FROM generate_series(1,254) AS available(n)
WHERE NOT EXISTS (SELECT 1 FROM route_policies p WHERE p.ordinal=available.n)
ORDER BY n LIMIT 1;

-- name: AddPolicy :one
INSERT INTO route_policies(id,name,ordinal,direct_domains,block_domains,created_at,updated_at)
VALUES (gen_random_uuid(),@name,@ordinal,@direct_domains::text[],@block_domains::text[],
        date_trunc('milliseconds',statement_timestamp()),date_trunc('milliseconds',statement_timestamp())) RETURNING *;

-- name: LockPolicy :one
SELECT * FROM route_policies WHERE id = @id FOR UPDATE;

-- name: ChangePolicy :one
UPDATE route_policies SET name=COALESCE(sqlc.narg(name)::text,name),
direct_domains=COALESCE(sqlc.narg(direct_domains)::text[],direct_domains),
block_domains=COALESCE(sqlc.narg(block_domains)::text[],block_domains),
updated_at=date_trunc('milliseconds',statement_timestamp()) WHERE id = @id RETURNING *;

-- name: DropPolicy :exec
DELETE FROM route_policies WHERE id = @id;
