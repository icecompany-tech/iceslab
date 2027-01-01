-- name: ListRegions :many
SELECT r.id, r.name, r.code, r.created_at, r.updated_at,
       (SELECT count(*) FROM nodes AS n WHERE n.region_id = r.id)::bigint AS node_count
FROM regions AS r
ORDER BY r.name;

-- name: GetRegion :one
SELECT * FROM regions WHERE id = @id;

-- name: CreateRegion :one
INSERT INTO regions (name, code, created_at, updated_at)
VALUES (@name, @code, date_trunc('milliseconds', statement_timestamp()), date_trunc('milliseconds', statement_timestamp()))
RETURNING *;

-- name: UpdateRegion :one
UPDATE regions SET
    name = COALESCE(sqlc.narg(name)::varchar, name),
    code = COALESCE(sqlc.narg(code)::varchar, code),
    updated_at = date_trunc('milliseconds', statement_timestamp())
WHERE id = @id
RETURNING *;

-- name: DeleteRegion :one
DELETE FROM regions WHERE id = @id RETURNING id;

-- name: NodeNames :many
SELECT id, name
FROM nodes
WHERE id = ANY(@ids::uuid[]) AND (@include_deleted::boolean OR deleted_at IS NULL);

-- name: NodeFacts :many
SELECT id, (deleted_at IS NOT NULL)::boolean AS deleted, cores
FROM nodes
WHERE id = ANY(@ids::uuid[]);

-- name: NodeCascadeCapabilities :many
SELECT id, name, cores, chain_status
FROM nodes
WHERE id = ANY(@ids::uuid[]) AND deleted_at IS NULL;

-- name: NodePersonalSourceCapabilities :one
SELECT cores
FROM nodes
WHERE id = @id AND deleted_at IS NULL AND status <> 'disabled';
-- name: NodeLinkStamps :many
SELECT id, link_changed_at
FROM nodes
WHERE id = ANY(@ids::uuid[]);

-- name: MembershipNodes :many
SELECT id, (last_inbound_sync_at IS NOT NULL)::boolean AS configured
FROM nodes WHERE deleted_at IS NULL AND status <> 'disabled'
  AND (sqlc.narg(node_id)::uuid IS NULL OR id = sqlc.narg(node_id)::uuid)
ORDER BY id;

-- name: LiveNodes :many
SELECT id, name
FROM nodes
WHERE deleted_at IS NULL;

-- name: LiveNodeResolvers :many
SELECT id, name, dns
FROM nodes
WHERE deleted_at IS NULL;

-- name: NodeGeoFacts :many
SELECT id, geo
FROM nodes
WHERE id = ANY(@ids::uuid[]);

-- name: NodePage :many
SELECT id, name, address, protocol, country_code, status, last_status_change, last_status_message, cert_not_after,
       cert_from_handshake, core_restarts, core_version, chain_status, chain_sent_at, consumption_multiplier_tenths,
       region_id, max_users, domain, hardening, warp_enabled, singbox_engine, intended_engines, dns, cores,
       core_versions, geo, hysteria_tls, created_at, updated_at
FROM nodes
WHERE deleted_at IS NULL
  AND (sqlc.narg(status)::text IS NULL OR status = sqlc.narg(status)::text)
  AND (sqlc.narg(region_id)::uuid IS NULL OR region_id = sqlc.narg(region_id)::uuid)
ORDER BY created_at DESC
LIMIT @page_limit::int OFFSET @page_offset::bigint;

-- name: NodeCount :one
SELECT count(*)::int
FROM nodes
WHERE deleted_at IS NULL
  AND (sqlc.narg(status)::text IS NULL OR status = sqlc.narg(status)::text)
  AND (sqlc.narg(region_id)::uuid IS NULL OR region_id = sqlc.narg(region_id)::uuid);

-- name: LiveNode :many
SELECT id, name, address, protocol, country_code, status, last_status_change, last_status_message, cert_not_after,
       cert_from_handshake, core_restarts, core_version, chain_status, chain_sent_at, consumption_multiplier_tenths,
       region_id, max_users, domain, hardening, warp_enabled, singbox_engine, intended_engines, dns, cores,
       core_versions, geo, hysteria_tls, created_at, updated_at
FROM nodes
WHERE id = @id AND deleted_at IS NULL;

-- name: NodeChainSecret :many
SELECT chain_secret
FROM nodes
WHERE id = @id;

-- name: NodeStates :many
SELECT id, name, status, chain_status
FROM nodes
WHERE id = ANY(@ids::uuid[]);

-- name: RenderNode :many
SELECT id, address, domain, status, (deleted_at IS NOT NULL)::boolean AS deleted, dns, hysteria_tls, awg3_geometry,
       warp_enabled, warp_account
FROM nodes
WHERE id = @id;

-- name: LiveAddresses :many
SELECT id, address
FROM nodes
WHERE id = ANY(@ids::uuid[]) AND deleted_at IS NULL;

-- name: Addresses :many
SELECT id, address
FROM nodes
WHERE id = ANY(@ids::uuid[]);

-- name: PolicyDrawn :many
SELECT policy_drawn
FROM nodes
WHERE id = @id AND deleted_at IS NULL;

-- name: OperatorNodeIdentity :one
SELECT ca.cert_pem, ca.panel_client_cert_pem, ca.panel_client_key_pem
FROM keygen_ca AS ca
WHERE ca.id = 1 AND EXISTS (
  SELECT 1 FROM nodes WHERE address = @address AND deleted_at IS NULL
);

-- name: UserTransportTarget :one
SELECT n.address, ca.cert_pem, ca.panel_client_cert_pem, ca.panel_client_key_pem
FROM nodes AS n CROSS JOIN keygen_ca AS ca
WHERE n.id = @node_id AND n.deleted_at IS NULL AND n.status <> 'disabled'
  AND ca.id = 1;

-- name: LockPortCleanupTarget :one
SELECT n.id FROM nodes n CROSS JOIN keygen_ca ca
WHERE n.id = @node_id AND ca.id=1 AND n.deleted_at IS NULL AND n.status<>'disabled'
FOR SHARE OF n,ca NOWAIT;

-- name: RecordInboundChain :exec
UPDATE nodes SET chain_sent_at = sqlc.narg(sent_at)::timestamptz
WHERE id = sqlc.arg(node_id)::uuid;

-- name: LockHostCreationNode :one
SELECT name FROM nodes WHERE id = @id AND deleted_at IS NULL FOR UPDATE;

-- name: HostCreationNodeFacts :one
SELECT name, protocol, singbox_engine, intended_engines, cores, core_versions
FROM nodes WHERE id = @id AND deleted_at IS NULL;

-- name: HostCreationCoreRecommendation :one
SELECT COALESCE(
 (SELECT recommended FROM core_release_sources WHERE engine = @engine::text AND engine = 'hysteria'),
 (SELECT recommended FROM xray_catalog_policies WHERE catalog_id = @engine::text AND catalog_id <> 'hysteria'), ''
)::text AS recommended;

-- name: HostCreationReservedOwners :many
SELECT (q.entry ->> 'owner')::text AS owner
FROM nodes n
CROSS JOIN LATERAL (
 SELECT c.ord AS core_index, p.ord AS port_index, p.entry FROM
 jsonb_array_elements(NULLIF(n.cores -> 'cores', 'null'::jsonb)) WITH ORDINALITY AS c(entry,ord)
 CROSS JOIN LATERAL jsonb_array_elements(NULLIF(c.entry -> 'reservedPorts', 'null'::jsonb)) WITH ORDINALITY AS p(entry,ord)
 UNION ALL
 SELECT 9223372036854775807::bigint, p.ord, p.entry FROM
 jsonb_array_elements(NULLIF(n.chain_status -> 'reservedPorts', 'null'::jsonb)) WITH ORDINALITY AS p(entry,ord)
) AS q
WHERE n.id = @node_id AND n.deleted_at IS NULL
 AND q.entry -> 'port' = to_jsonb(@port::integer)
 AND q.entry ->> 'transport' = @transport::text
ORDER BY q.core_index, q.port_index;

-- name: ListPollNodes :many
SELECT n.id,n.address,n.status,(n.chain_sent_at IS NOT NULL)::boolean AS chain_expected,
 n.consumption_multiplier_tenths,n.applied_revision,n.desired_revision,n.xmin::text AS row_version,
 n.protocol,n.singbox_engine,n.intended_engines,n.core_restarts,n.cores,n.policy_drawn,n.geo,n.chain_status,n.core_version,n.cert_not_after,n.cert_from_handshake
FROM nodes AS n WHERE n.deleted_at IS NULL AND n.status <> 'disabled' ORDER BY n.id;

-- name: ApplyHealthPoll :execrows
UPDATE nodes AS n SET
 last_status_change=CASE WHEN n.status <> @status THEN @observed_at::timestamptz ELSE n.last_status_change END,
 status = @status,last_status_message=sqlc.narg(message)::text,
 core_version=COALESCE(sqlc.narg(core_version)::text,n.core_version),
 core_restarts=COALESCE(sqlc.narg(restarts)::jsonb,n.core_restarts),
 cores=COALESCE(sqlc.narg(inventory)::jsonb,n.cores),
 chain_status=CASE WHEN @reachable::boolean THEN sqlc.narg(chain)::jsonb ELSE n.chain_status END,
 geo=CASE WHEN @replace_geo::boolean THEN sqlc.narg(geo)::jsonb ELSE n.geo END,
 policy_drawn=COALESCE(sqlc.narg(policy)::jsonb,n.policy_drawn),
 cert_not_after=COALESCE(sqlc.narg(cert_end)::timestamptz,n.cert_not_after),
 cert_from_handshake=CASE WHEN sqlc.narg(cert_end)::timestamptz IS NOT NULL THEN @handshake::boolean ELSE n.cert_from_handshake END,
 intended_engines=CASE WHEN @replace_intent::boolean THEN @intended::text[] ELSE n.intended_engines END,
 protocol=CASE WHEN @replace_intent::boolean THEN @protocol::text ELSE n.protocol END,
 singbox_engine=CASE WHEN @replace_intent::boolean THEN @singbox::boolean ELSE n.singbox_engine END,
 updated_at=CASE WHEN @changed::boolean OR n.status <> @status OR n.last_status_message IS DISTINCT FROM sqlc.narg(message)::text
 THEN @observed_at::timestamptz ELSE n.updated_at END
WHERE n.id = @id AND n.address = @address AND n.xmin::text = @row_version::text AND n.deleted_at IS NULL AND n.status<>'disabled';

-- name: PruneBootstrapTokens :execrows
DELETE FROM node_bootstrap_tokens WHERE expires_at < sqlc.arg(cutoff)::timestamptz OR consumed_at IS NOT NULL;

-- name: ListMetricsTargets :many
SELECT id,address FROM nodes
WHERE deleted_at IS NULL AND status NOT IN ('disabled','unreachable') ORDER BY id;

-- name: GetPollNode :one
SELECT n.id,n.address,n.status,(n.chain_sent_at IS NOT NULL)::boolean AS chain_expected,
 n.consumption_multiplier_tenths,n.applied_revision,n.desired_revision,n.xmin::text AS row_version,
 n.protocol,n.singbox_engine,n.intended_engines,n.core_restarts,n.cores,n.policy_drawn,n.geo,n.chain_status,n.core_version,n.cert_not_after,n.cert_from_handshake
FROM nodes AS n WHERE n.deleted_at IS NULL AND n.status <> 'disabled' AND n.id = @id;

-- name: ListPollNodeIDs :many
SELECT id FROM nodes WHERE deleted_at IS NULL AND status <> 'disabled' ORDER BY id;

-- name: LockCoreInstallTarget :one
SELECT id,name,address,status
FROM nodes
WHERE id = @id AND deleted_at IS NULL
FOR UPDATE;

-- name: RetireLiveNode :execrows
UPDATE nodes SET deleted_at=now(), chain_secret=NULL, hysteria_tls=NULL,
 warp_account=NULL, public_key=NULL, updated_at=now()
WHERE id = @id AND deleted_at IS NULL;

-- name: LockAWGGeometry :one
SELECT (awg3_geometry IS NULL)::boolean AS missing FROM nodes WHERE id = @id AND deleted_at IS NULL FOR UPDATE;

-- name: InitializeAWGGeometry :exec
UPDATE nodes SET awg3_geometry = @geometry::jsonb, link_changed_at = now(), updated_at = now()
WHERE id = @id AND awg3_geometry IS NULL AND deleted_at IS NULL;

-- name: LockHysteriaTLS :one
SELECT address, (hysteria_tls IS NULL)::boolean AS missing FROM nodes WHERE id = @id AND deleted_at IS NULL FOR UPDATE;

-- name: SaveHysteriaTLS :exec
UPDATE nodes SET hysteria_tls = @material::jsonb, link_changed_at = now(), updated_at = now()
WHERE id = @id AND deleted_at IS NULL AND (@rotate::boolean OR hysteria_tls IS NULL);

-- name: RegisterNodeWarp :execrows
UPDATE nodes SET warp_enabled = true, warp_account = @account::jsonb, updated_at = now()
WHERE id = @id AND deleted_at IS NULL;

-- name: DisableNodeWarp :execrows
UPDATE nodes SET warp_enabled = false, updated_at = now() WHERE id = @id AND deleted_at IS NULL;

-- name: NodePortInventory :one
SELECT cores FROM nodes WHERE id = @id AND deleted_at IS NULL;

-- name: SessionTargets :many
SELECT id, name, status FROM nodes WHERE deleted_at IS NULL ORDER BY name;

-- name: SessionTarget :one
SELECT id, name, status FROM nodes WHERE id = @id AND deleted_at IS NULL;

-- name: LockNodeEdit :one
SELECT name, address, core_recipes, core_versions, intended_engines
FROM nodes WHERE id = @id AND deleted_at IS NULL FOR UPDATE;

-- name: OtherNodeName :one
SELECT EXISTS(SELECT 1 FROM nodes WHERE name = @name AND deleted_at IS NULL AND id <> @id);

-- name: OtherNodeAddress :one
SELECT EXISTS(SELECT 1 FROM nodes WHERE address = @address AND deleted_at IS NULL AND id <> @id);

-- name: SaveNodeEdit :exec
UPDATE nodes SET
    updated_at = now(),
    name = COALESCE(sqlc.narg(name)::varchar, name),
    address = COALESCE(sqlc.narg(address)::varchar, address),
    country_code = CASE WHEN @has_country::boolean THEN sqlc.narg(country_code)::varchar ELSE country_code END,
    domain = CASE WHEN @has_domain::boolean THEN sqlc.narg(domain)::varchar ELSE domain END,
    region_id = CASE WHEN @has_region::boolean THEN sqlc.narg(region_id)::uuid ELSE region_id END,
    max_users = CASE WHEN @has_max::boolean THEN sqlc.narg(max_users)::int ELSE max_users END,
    consumption_multiplier_tenths = COALESCE(sqlc.narg(multiplier)::int, consumption_multiplier_tenths),
    hardening = CASE WHEN @has_hardening::boolean THEN sqlc.narg(hardening)::jsonb ELSE hardening END,
    core_recipes = COALESCE(sqlc.narg(core_recipes)::jsonb, core_recipes),
    core_versions = COALESCE(sqlc.narg(core_versions)::jsonb, core_versions),
    link_changed_at = CASE WHEN @link_changed::boolean THEN now() ELSE link_changed_at END
WHERE id = @id AND deleted_at IS NULL;

-- name: SaveNodeDNS :exec
-- Keep UPDATE OF dns triggers out of unrelated patches.
UPDATE nodes SET dns = sqlc.narg(dns)::jsonb WHERE id = @id AND deleted_at IS NULL;

-- name: EnsureNodeChainSecret :exec
UPDATE nodes SET chain_secret = @secret::bytea
WHERE id = @id AND chain_secret IS NULL AND deleted_at IS NULL;
