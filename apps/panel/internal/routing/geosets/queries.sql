-- name: CreateGeoSource :exec
INSERT INTO geo_sets (id,name,kind,source_type,url,sha256_source,sha256_manual,refresh_hours,filename,updated_at)
VALUES(@id,@name,@kind,@source_type,sqlc.narg(url),sqlc.narg(sha256_source),sqlc.narg(sha256_manual),sqlc.narg(refresh_hours),sqlc.narg(filename),now());

-- name: LockedGeoSource :one
SELECT s.id,s.name,s.kind,s.source_type,s.status,s.current_version_id,s.url,s.sha256_source,s.sha256_manual,s.refresh_hours,v.version,v.sha256
FROM geo_sets AS s LEFT JOIN geo_set_versions AS v ON v.id=s.current_version_id
WHERE s.id= @id FOR UPDATE OF s;

-- name: GeoNameTaken :one
SELECT EXISTS(SELECT 1 FROM geo_sets WHERE name= @name AND id<> @id);

-- name: PatchGeoSource :exec
UPDATE geo_sets SET name= @name,url=sqlc.narg(url),sha256_source=sqlc.narg(sha256_source),sha256_manual=sqlc.narg(sha256_manual),
refresh_hours=sqlc.narg(refresh_hours),status= @status,updated_at=now() WHERE id= @id;

-- name: CheckingGeoSource :exec
UPDATE geo_sets SET status='checking',updated_at=now() WHERE id= @id;

-- name: UpdateGeoFilename :exec
UPDATE geo_sets SET filename= @filename,status='checking',updated_at=now() WHERE id= @id;

-- name: GeoVersionHashes :many
SELECT sha256 FROM geo_set_versions WHERE geo_set_id= @id;

-- name: DeleteGeoSource :exec
DELETE FROM geo_sets WHERE id= @id;

-- name: DropUnusedGeoBlobs :exec
DELETE FROM geo_blobs b WHERE sha256::text = ANY(@hashes::text[]) AND NOT EXISTS (SELECT 1 FROM geo_set_versions v WHERE v.sha256=b.sha256);

-- name: StoreGeoBlob :exec
INSERT INTO geo_blobs(sha256,data,size_bytes) VALUES(@sha256,@data,@size_bytes) ON CONFLICT (sha256) DO NOTHING;

-- name: StoreGeoVersion :one
INSERT INTO geo_set_versions(id,geo_set_id,version,sha256,size_bytes,fetched_at,tags,source_sha256,etag,last_modified)
VALUES(@id,@set_id,@version,@sha256,@size_bytes,now(),@tags,@source_sha256,sqlc.narg(etag),sqlc.narg(last_modified))
ON CONFLICT(geo_set_id,sha256) DO UPDATE SET version=EXCLUDED.version,fetched_at=EXCLUDED.fetched_at,etag=EXCLUDED.etag,last_modified=EXCLUDED.last_modified RETURNING id;

-- name: VerifyGeoSource :exec
UPDATE geo_sets SET current_version_id= @version_id,format= @format,status='verified',checked_at=now(),updated_at=now(),error=NULL WHERE id= @id;

-- name: BreakGeoSource :exec
UPDATE geo_sets SET status='broken',checked_at=now(),updated_at=now(),error= @reason WHERE id= @id;

-- name: GeoFetchSnapshot :one
SELECT s.id,s.kind,s.name,s.source_type,s.url,s.sha256_source,s.sha256_manual,s.current_version_id,s.xmin::text AS row_version,v.sha256,v.etag,v.last_modified
FROM geo_sets s LEFT JOIN geo_set_versions v ON v.id=s.current_version_id WHERE s.id=sqlc.arg(id);

-- name: RefreshUnchangedGeo :exec
UPDATE geo_sets SET status='verified',error=NULL,updated_at=now(),checked_at=now() WHERE id=sqlc.arg(id);

-- name: SetGeoBuiltinTag :exec
UPDATE geo_sets SET source_tag=sqlc.arg(tag),updated_at=now() WHERE id=sqlc.arg(id);

-- name: EnsureBuiltinGeo :exec
INSERT INTO geo_sets(id,name,kind,source_type,source_tag,status,updated_at)
VALUES(sqlc.arg(id),sqlc.arg(name),sqlc.arg(kind),'builtin',sqlc.arg(tag),'checking',now()) ON CONFLICT(name) DO NOTHING;

-- name: GeoBuiltinID :one
SELECT id FROM geo_sets WHERE name=sqlc.arg(name) AND source_type='builtin';

-- name: DueGeoURLs :many
SELECT id FROM geo_sets
WHERE (source_type = 'url' OR (source_type = 'rule-url' AND url IS NOT NULL AND url <> ''))
  AND COALESCE(refresh_hours, 24) > 0
  AND (checked_at IS NULL OR
       checked_at + (CASE WHEN status = 'broken' THEN LEAST(COALESCE(refresh_hours, 24), 1)
                          ELSE COALESCE(refresh_hours, 24) END) * interval '1 hour' <= sqlc.arg(at_time)::timestamptz)
ORDER BY id FOR UPDATE SKIP LOCKED;

-- name: RecordRuleRefresh :exec
UPDATE geo_sets SET rule_entries = COALESCE(sqlc.narg(entries)::text[], rule_entries),
                    rule_revision = rule_revision + 1
WHERE id = sqlc.arg(id);
