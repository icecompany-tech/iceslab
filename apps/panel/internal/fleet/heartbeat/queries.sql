-- name: Identity :one
SELECT heartbeat_secret, status::text AS status, (deleted_at IS NOT NULL)::boolean AS gone
FROM nodes WHERE id = @id;
