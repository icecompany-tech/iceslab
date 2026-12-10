-- name: ActiveClashes :one
SELECT EXISTS(SELECT 1 FROM nodes n WHERE n.deleted_at IS NULL AND n.name = sqlc.arg(node_name)::text) AS by_name,
       EXISTS(SELECT 1 FROM nodes n WHERE n.deleted_at IS NULL AND n.address = sqlc.arg(node_address)::text) AS by_address;

-- name: AddNode :one
INSERT INTO nodes(id,name,address,protocol,intended_engines,singbox_engine,country_code,
  consumption_multiplier_tenths,region_id,max_users,domain,hardening,dns,core_versions,core_recipes,
  heartbeat_secret,updated_at)
VALUES(gen_random_uuid(),@name,@address,@protocol,@engines::text[],@singbox,
  sqlc.narg(country_code),@multiplier,sqlc.narg(region_id),sqlc.narg(max_users),sqlc.narg(domain),
  @hardening::jsonb,@dns::jsonb,@versions::jsonb,@recipes::jsonb,@heartbeat_secret,date_trunc('milliseconds',statement_timestamp()))
RETURNING id;

-- name: CreateCatalog :one
-- One statement is one snapshot, even in the caller's READ COMMITTED transaction.
WITH hy AS (SELECT coalesce(sqlc.narg(hy_label)::text,
 (SELECT recommended FROM core_release_sources WHERE engine='hysteria' AND sqlc.arg(use_hy)::boolean)) AS label)
SELECT jsonb_build_object(
 'hyLabel', (SELECT label FROM hy),
 'hy', (SELECT to_jsonb(r) - 'id' FROM (SELECT label, version, origin, tag, repository, issue, manifest
        FROM catalog_releases WHERE engine='hysteria' AND published AND label=(SELECT label FROM hy)) r),
 'entries', (SELECT jsonb_object_agg(id::text,adapter) FROM core_catalog_entries WHERE id = ANY(@custom_ids::uuid[])),
 'policies', (SELECT jsonb_object_agg(catalog_id,recommended) FROM xray_catalog_policies WHERE catalog_id = ANY(@ids::text[])),
 'versions', (SELECT jsonb_agg(to_jsonb(r) ORDER BY r.catalog_id,r.version) FROM
        (SELECT catalog_id, version, origin, visibility, tag, repository, assets FROM xray_catalog_versions
         WHERE catalog_id = ANY(@ids::text[])) r)
)::jsonb AS data;


-- name: RedeemNode :one
SELECT id,name,address,protocol,singbox_engine,intended_engines,hardening,core_versions,core_recipes,heartbeat_secret
FROM nodes WHERE id = $1 AND deleted_at IS NULL FOR SHARE;

