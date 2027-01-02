-- name: PresetNames :many
SELECT id, name
FROM routing_presets
WHERE id = ANY(@ids::uuid[]);

-- name: GeoSets :many
SELECT s.id, s.name, s.kind, s.source_type, s.source_tag, s.url, s.sha256_source, s.refresh_hours, s.filename,
       s.format, s.status, s.checked_at, s.error, s.created_at, s.updated_at,
       v.version, v.sha256, v.source_sha256, v.size_bytes, v.fetched_at, v.tags,
       (v.id IS NOT NULL)::boolean AS has_current
FROM geo_sets s
LEFT JOIN geo_set_versions v ON v.id = s.current_version_id
WHERE (sqlc.narg(id)::uuid IS NULL OR s.id = sqlc.narg(id)::uuid)
  AND ((sqlc.narg(node_names)::text[] IS NULL AND s.rule_name IS NULL)
       OR s.name = ANY(sqlc.narg(node_names)::text[]))
ORDER BY s.source_type, s.name;

-- name: GeoBlob :many
SELECT data
FROM geo_blobs
WHERE sha256 = @sha256;

-- name: GeoVersions :many
SELECT id, version, sha256, size_bytes
FROM geo_set_versions
WHERE id = ANY(@ids::uuid[]);

-- name: OutboundsByID :many
SELECT id, type, config
FROM named_outbounds
WHERE id = ANY(@ids::uuid[]);

-- name: LockOutboundTypes :many
SELECT id, type
FROM named_outbounds
WHERE id = ANY(@ids::uuid[])
ORDER BY id
FOR SHARE;
