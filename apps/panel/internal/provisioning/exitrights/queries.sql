-- name: GetExitLease :one
SELECT id, operation_key, version, state, user_id, squad_id, pool_id, product, protocol,
       candidate_id, node_id, host(public_ip) AS public_ip, COALESCE(host(external_ip), ''::text) AS external_ip, expires_at, ttl_nanos,
       quarantine_until, quarantine_nanos, request_digest, resource_scope, owner_id, group_id,
       candidate_weight, candidate_capacity, candidate_healthy, candidate_confirmed, candidate_state
FROM panel.exit_leases WHERE id = $1 FOR UPDATE;

-- name: ManagedRegionalDirections :many
SELECT DISTINCT direction_id FROM panel.shared_exit_region_claims
WHERE cascade_id=sqlc.arg(cascade_id)::uuid ORDER BY direction_id;

-- name: BlockedRegionalCascades :many
-- An entry can still use Auto, so suppress it as a whole while a
-- conflicted member is present or an affected node lacks its revision.
WITH managed AS (
    SELECT r.cascade_id,r.node_id FROM panel.shared_exit_region_claims r
), affected AS (
    SELECT cascade_id,node_id FROM managed
    UNION
    SELECT p.cascade_id,n.node_id FROM cascade_positions p
    JOIN cascade_position_nodes n ON n.position_id=p.id
    WHERE p.cascade_id IN (SELECT cascade_id FROM managed)
    UNION
    SELECT d.cascade_id,n.node_id FROM cascade_directions d
    JOIN cascade_direction_nodes n ON n.direction_id=d.id
    WHERE d.cascade_id IN (SELECT cascade_id FROM managed)
)
SELECT d.cascade_id FROM panel.shared_exit_region_claims r
JOIN cascade_direction_nodes dn ON dn.node_id=r.node_id
JOIN cascade_directions d ON d.id=dn.direction_id
JOIN nodes n ON n.id=r.node_id
WHERE r.conflicted OR r.direction_id<>dn.direction_id OR n.region_id IS DISTINCT FROM r.region_id
   OR n.deleted_at IS NOT NULL OR n.status<>'online'
UNION
SELECT r.cascade_id FROM panel.shared_exit_region_claims r
WHERE NOT EXISTS (SELECT FROM cascade_directions d
                  WHERE d.id=r.direction_id AND d.cascade_id=r.cascade_id AND d.tag=r.direction_tag)
UNION
SELECT a.cascade_id FROM affected a LEFT JOIN nodes n ON n.id=a.node_id
WHERE n.id IS NULL OR n.deleted_at IS NOT NULL OR n.desired_revision<=0
   OR n.applied_revision<>n.desired_revision OR n.last_inbound_sync_at IS NULL
   OR n.last_inbound_sync_error IS NOT NULL
ORDER BY 1;

-- name: HasRegionalExitClaim :one
-- A first removal must still leave a durable link to the old exit.
SELECT EXISTS (
    SELECT FROM panel.shared_exit_region_claims r
    JOIN cascade_directions d ON d.id=r.direction_id AND d.cascade_id=r.cascade_id AND d.tag=r.direction_tag
    WHERE r.node_id=sqlc.arg(node_id)::uuid AND r.direction_id=sqlc.arg(direction_id)::uuid
      AND r.region_id=sqlc.arg(region_id)::uuid
)::boolean AS pinned;

-- name: CanDetachRegionalConflict :one
-- A foreign dedicated NAT claim can only authorize removal of an already
-- quarantined member, never admission or bypass of a local VPS lease.
SELECT EXISTS (
    SELECT FROM panel.shared_exit_region_claims r
    WHERE r.conflicted AND r.node_id=sqlc.arg(node_id)::uuid
      AND r.direction_id=sqlc.arg(direction_id)::uuid AND r.region_id=sqlc.arg(region_id)::uuid
      AND NOT EXISTS (SELECT FROM panel.exit_leases l
          WHERE l.state<>'released' AND panel.exit_node_key(l.node_id)=r.node_id::text)
)::boolean AS allowed;

-- name: OtherRegionalClaim :one
SELECT EXISTS (
    SELECT FROM panel.shared_exit_region_claims r
    WHERE (r.node_id = sqlc.arg(node_id)::uuid OR r.public_ip = host(sqlc.arg(public_ip)::text::inet)::inet)
      AND (r.conflicted OR r.node_id <> sqlc.arg(node_id)::uuid OR r.region_id <> sqlc.arg(region_id)::uuid
           OR r.direction_id <> sqlc.arg(direction_id)::uuid OR r.public_ip <> host(sqlc.arg(public_ip)::text::inet)::inet)
)::boolean AS taken;

-- name: ClaimRegionalExit :execrows
INSERT INTO panel.shared_exit_region_claims(node_id,region_id,direction_id,public_ip,cascade_id,direction_tag)
SELECT sqlc.arg(node_id)::uuid, sqlc.arg(region_id)::uuid, sqlc.arg(direction_id)::uuid,
       host(sqlc.arg(public_ip)::text::inet)::inet,d.cascade_id,d.tag
FROM cascade_directions d JOIN cascade_direction_nodes dn ON dn.direction_id=d.id
WHERE d.id=sqlc.arg(direction_id)::uuid AND dn.node_id=sqlc.arg(node_id)::uuid
ON CONFLICT(node_id) DO UPDATE SET region_id=EXCLUDED.region_id,
    cascade_id=EXCLUDED.cascade_id,direction_tag=EXCLUDED.direction_tag,
    direction_id=EXCLUDED.direction_id, public_ip=EXCLUDED.public_ip;

-- name: ReadDedicatedAssignments :many
-- The assignment links to an opaque private lease. Expose only lifecycle
-- state after checking the server-issued operation key and both owners.
SELECT id, operation_key, version, state, user_id, owner_id, product
FROM panel.exit_leases WHERE id=ANY(sqlc.arg(ids)::uuid[]) AND resource_scope='dedicated_node';

-- name: ReadDedicatedConflicts :one
-- Report each resource once, even if both its node and its public address match.
-- Timeouts and quarantine do not release a claim.
SELECT (SELECT count(*) FROM panel.shared_exit_candidates sc
        WHERE panel.dedicated_node_uuid(sc.node_id) = sqlc.arg(node_id)::uuid
           OR host(sc.public_ip) = ANY(sqlc.arg(public_ips)::text[]))::bigint AS shared_addresses,
       count(*) FILTER (WHERE l.resource_scope <> 'dedicated_node')::bigint AS other_leases,
       count(*) FILTER (WHERE l.resource_scope = 'dedicated_node')::bigint AS dedicated_leases,
       panel.dedicated_cascade_count(sqlc.arg(node_id)::uuid)::bigint AS cascades,
       panel.dedicated_native_count(sqlc.arg(node_id)::uuid)::bigint AS native_links,
       (SELECT count(*) FROM public.profile_node_bindings b
        WHERE b.node_id = sqlc.arg(node_id)::uuid AND b.enabled)::bigint AS ordinary_bindings
FROM panel.exit_leases l
WHERE l.state <> 'released'
  AND (panel.dedicated_node_uuid(l.node_id) = sqlc.arg(node_id)::uuid
       OR host(l.public_ip) = ANY(sqlc.arg(public_ips)::text[])
       OR EXISTS (SELECT FROM panel.exit_lease_address_claims c
                  WHERE c.lease_id = l.id AND host(c.public_ip) = ANY(sqlc.arg(public_ips)::text[])));

-- name: LockExitCatalogForReserve :one
SELECT fence_id
FROM panel.shared_exit_catalog_fence
WHERE fence_id = true
FOR SHARE;

-- name: HasSharedExitConflict :one
SELECT EXISTS (
    SELECT FROM panel.shared_exit_candidates
    WHERE public_ip = host(sqlc.arg(public_ip)::text::inet)::inet
       OR (
           sqlc.arg(resource_scope)::text = 'dedicated_node'
           AND panel.exit_node_key(node_id) = panel.exit_node_key(sqlc.arg(node_id)::text)
       )
) AS conflict;

-- name: FenceExitCatalog :execrows
UPDATE panel.shared_exit_catalog_fence
SET touched_at = clock_timestamp()
WHERE fence_id = true;

-- name: CreateSharedPool :exec
INSERT INTO panel.shared_exit_pools (pool_id)
VALUES (sqlc.arg(pool_id)::text)
ON CONFLICT (pool_id) DO NOTHING;

-- name: LockSharedPool :one
SELECT pool_id, revision, next_batch_at
FROM panel.shared_exit_pools
WHERE pool_id = sqlc.arg(pool_id)::text
FOR UPDATE;

-- name: ReadSharedPoolRevision :one
SELECT pool_id, revision
FROM panel.shared_exit_pools
WHERE pool_id = sqlc.arg(pool_id)::text;

-- name: AdvanceSharedPool :execrows
UPDATE panel.shared_exit_pools
SET revision = revision + 1,
    next_batch_at = GREATEST(
        next_batch_at,
        clock_timestamp() + sqlc.arg(wait_micros)::bigint * interval '1 microsecond'
    )
WHERE pool_id = sqlc.arg(pool_id)::text AND revision = sqlc.arg(revision)::bigint;

-- name: FinishSharedBatch :one
UPDATE panel.shared_exit_pools
SET next_batch_at = GREATEST(next_batch_at, clock_timestamp() + sqlc.arg(wait_micros)::bigint * interval '1 microsecond')
WHERE pool_id = sqlc.arg(pool_id)::text AND revision = sqlc.arg(revision)::bigint
RETURNING next_batch_at;

-- name: SharedClock :one
SELECT clock_timestamp()::timestamptz;

-- name: ListSharedCandidates :many
SELECT pool_id, candidate_id, node_id, host(public_ip)::text AS public_ip,
       group_id, weight, capacity, soft_limit, healthy, confirmed,
       EXISTS (SELECT FROM panel.exit_lease_address_claims claim
           WHERE claim.public_ip=host(c.public_ip)::inet)::boolean AS dedicated_conflict
FROM panel.shared_exit_candidates c
WHERE pool_id = sqlc.arg(pool_id)::text
ORDER BY candidate_id;

-- name: MarkSharedCandidateUnhealthy :execrows
UPDATE panel.shared_exit_candidates
SET healthy = false
WHERE pool_id = sqlc.arg(pool_id)::text
  AND candidate_id = sqlc.arg(candidate_id)::text
  AND public_ip = host(sqlc.arg(public_ip)::text::inet)::inet;

-- name: InsertSharedCandidate :execrows
INSERT INTO panel.shared_exit_candidates (
    pool_id, candidate_id, node_id, public_ip, group_id,
    weight, capacity, soft_limit, healthy, confirmed
)
SELECT sqlc.arg(pool_id)::text, sqlc.arg(candidate_id)::text, sqlc.arg(node_id)::text,
       host(sqlc.arg(public_ip)::text::inet)::inet, sqlc.arg(group_id)::text,
       sqlc.arg(weight)::integer, sqlc.arg(capacity)::integer, sqlc.arg(soft_limit)::integer,
       sqlc.arg(healthy)::boolean, sqlc.arg(confirmed)::boolean
WHERE NOT EXISTS (
    SELECT FROM panel.exit_leases AS l
    WHERE l.state <> 'released'
      AND (
          l.public_ip = host(sqlc.arg(public_ip)::text::inet)::inet
          OR (l.resource_scope = 'dedicated_node' AND panel.exit_node_key(l.node_id) = panel.exit_node_key(sqlc.arg(node_id)::text))
      )
);

-- name: ClearSharedCandidates :exec
DELETE FROM panel.shared_exit_candidates
WHERE pool_id = sqlc.arg(pool_id)::text;

-- name: ListSharedAssignments :many
SELECT pool_id, user_id, squad_id, product, candidate_id
FROM panel.shared_exit_assignments
WHERE pool_id = sqlc.arg(pool_id)::text
ORDER BY user_id;

-- name: PutSharedAssignment :exec
INSERT INTO panel.shared_exit_assignments (pool_id, user_id, squad_id, product, candidate_id)
VALUES (sqlc.arg(pool_id)::text, sqlc.arg(user_id)::text, sqlc.arg(squad_id)::text, sqlc.arg(product)::text, sqlc.arg(candidate_id)::text)
ON CONFLICT (pool_id, user_id) DO UPDATE SET
    squad_id = EXCLUDED.squad_id,
    product = EXCLUDED.product,
    candidate_id = EXCLUDED.candidate_id;

-- name: DeleteRevokedSharedAssignments :execrows
DELETE FROM panel.shared_exit_assignments
WHERE pool_id = sqlc.arg(pool_id)::text AND user_id = ANY(sqlc.arg(user_ids)::text[]);

-- name: ClearUnusedSharedCandidates :exec
DELETE FROM panel.shared_exit_candidates AS c
WHERE c.pool_id = sqlc.arg(pool_id)::text
  AND NOT EXISTS (SELECT FROM panel.shared_exit_assignments a
                  WHERE a.pool_id=c.pool_id AND a.candidate_id=c.candidate_id);

-- name: UpdateOccupiedSharedCandidate :execrows
UPDATE panel.shared_exit_candidates c
SET weight=sqlc.arg(weight)::integer, capacity=sqlc.arg(capacity)::integer,
    soft_limit=sqlc.arg(soft_limit)::integer, confirmed=sqlc.arg(confirmed)::boolean,
    healthy=sqlc.arg(healthy)::boolean
WHERE c.pool_id=sqlc.arg(pool_id)::text AND c.candidate_id=sqlc.arg(candidate_id)::text
  AND c.node_id=sqlc.arg(node_id)::text AND c.group_id=sqlc.arg(group_id)::text
  AND c.public_ip=host(sqlc.arg(public_ip)::text::inet)::inet
  AND EXISTS (SELECT FROM panel.shared_exit_assignments a
              WHERE a.pool_id=c.pool_id AND a.candidate_id=c.candidate_id);

-- name: LockDedicatedSharedConflict :many
SELECT lease_id FROM panel.exit_lease_address_claims
WHERE public_ip=host(sqlc.arg(public_ip)::text::inet)::inet
ORDER BY lease_id FOR SHARE;

-- name: GetExitLeaseByOperation :one
SELECT id, operation_key, version, state, user_id, squad_id, pool_id, product, protocol,
       candidate_id, node_id, host(public_ip) AS public_ip, COALESCE(host(external_ip), ''::text) AS external_ip, expires_at, ttl_nanos,
       quarantine_until, quarantine_nanos, request_digest, resource_scope, owner_id, group_id,
       candidate_weight, candidate_capacity, candidate_healthy, candidate_confirmed, candidate_state,
       COALESCE(paired_lease_id, '00000000-0000-0000-0000-000000000000'::uuid)::uuid AS paired_lease_id
FROM panel.exit_leases WHERE operation_key = $1 FOR UPDATE;

-- name: IsPairedExitLease :one
SELECT (paired_lease_id IS NOT NULL)::boolean AS paired
FROM panel.exit_leases WHERE id = $1;

-- name: InsertExitLease :one
INSERT INTO panel.exit_leases (
    id, operation_key, version, state, user_id, squad_id, pool_id, product, protocol,
    candidate_id, node_id, public_ip, expires_at, ttl_nanos, quarantine_until, quarantine_nanos,
    request_digest, resource_scope, owner_id, group_id, candidate_weight, candidate_capacity,
    candidate_healthy, candidate_confirmed, candidate_state, paired_lease_id
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12::inet, $13, $14, NULL, $15,
    $16, $17, $18, $19, $20, $21, $22, $23, $24,
    NULLIF($25::uuid, '00000000-0000-0000-0000-000000000000'::uuid)
)
RETURNING id;

-- name: ExpireDueDedicated :execrows
-- Match LeaseManager.Expire. Ownership, both receipts and all address
-- claims stay in place until a separately verified cleanup and release.
WITH due AS (
    SELECT l.id, l.version
    FROM panel.exit_leases l
    WHERE l.resource_scope = 'dedicated_node'
      AND l.state IN ('reserved', 'applying', 'active', 'paused')
      AND l.expires_at <= statement_timestamp()
    ORDER BY l.expires_at, l.id
    LIMIT 128
    FOR UPDATE SKIP LOCKED
)
UPDATE panel.exit_leases AS lease
SET state = 'withdrawing', version = lease.version + 1, updated_at = clock_timestamp()
FROM due
WHERE lease.id = due.id AND lease.version = due.version;

-- name: UpdateExitLeaseCAS :execrows
UPDATE panel.exit_leases
SET version = $2, state = $3, product = $4, protocol = $5, squad_id = $6,
    external_ip = NULLIF($7, '')::inet, expires_at = $8, quarantine_until = $9,
    request_digest = $10, updated_at = clock_timestamp()
WHERE id = $1 AND version = $11 AND operation_key = $12;

-- name: LockExitLeasePublicIP :many
SELECT id, resource_scope FROM panel.exit_leases
WHERE public_ip = $1::inet AND state <> 'released'
ORDER BY operation_key COLLATE "C"
FOR UPDATE;

-- name: LockExitLeaseNode :many
SELECT lease_id, dedicated FROM panel.exit_lease_node_locks
WHERE panel.exit_node_key(node_id) = panel.exit_node_key(sqlc.arg(node_id)::text) FOR UPDATE;

-- name: LockExitLeaseNodeAdvisory :exec
SELECT pg_advisory_xact_lock(hashtextextended('iceslab.exit_lease.node.' || panel.exit_node_key(sqlc.arg(node_id)::text), 0));

-- name: DeleteExitLeaseReceipts :exec
DELETE FROM panel.exit_lease_receipts WHERE lease_id = $1;

-- name: InsertExitLeaseNodeLock :exec
INSERT INTO panel.exit_lease_node_locks (node_id, lease_id, dedicated) VALUES ($1, $2, $3);

-- name: DeleteExitLeaseNodeLock :exec
DELETE FROM panel.exit_lease_node_locks WHERE node_id = $1 AND lease_id = $2;

-- name: InsertExitLeaseReceipt :exec
INSERT INTO panel.exit_lease_receipts (lease_id, side, version, public_ip) VALUES ($1, $2, $3, $4::inet);

-- name: ListExitLeaseReceipts :many
SELECT side, version, host(public_ip) AS public_ip FROM panel.exit_lease_receipts WHERE lease_id = $1 ORDER BY side;

-- name: InsertExitLeaseCleanup :exec
INSERT INTO panel.exit_lease_cleanups (lease_id, side, version, public_ip, sessions_closed, forwards_closed, cleaned_at)
VALUES ($1, $2, $3, $4::inet, $5, $6, $7);

-- name: ListExitLeaseCleanups :many
SELECT side, version, host(public_ip) AS public_ip, sessions_closed, forwards_closed, cleaned_at
FROM panel.exit_lease_cleanups WHERE lease_id = $1 ORDER BY side;

-- name: GetAssignmentProof :one
-- Activation advances the version. Renew and pause/resume keep the two
-- receipts. Reauthorization deletes them before a fresh pair can be applied.
SELECT l.squad_id, l.pool_id, l.protocol, l.candidate_id, l.node_id,
       l.resource_scope, l.request_digest, host(l.public_ip) AS public_ip, l.expires_at
FROM panel.exit_leases l
JOIN panel.exit_lease_receipts a ON a.lease_id = l.id AND a.side = 'entry'
JOIN panel.exit_lease_receipts b ON b.lease_id = l.id AND b.side = 'exit'
JOIN panel.exit_lease_node_locks n ON n.node_id = l.node_id AND n.lease_id = l.id
WHERE l.id = $1 AND l.version = $2 AND l.product = $3 AND l.user_id = $4
  AND l.owner_id = l.user_id AND l.state = 'active' AND l.expires_at > $5
  AND l.quarantine_until IS NULL AND l.operation_key <> '' AND l.pool_id <> ''
  AND l.candidate_id <> '' AND l.node_id <> ''
  AND l.resource_scope IN ('personal', 'dedicated_node')
  AND l.candidate_healthy AND l.candidate_confirmed AND l.candidate_state = 'confirmed'
  AND masklen(l.public_ip) = CASE WHEN family(l.public_ip) = 4 THEN 32 ELSE 128 END
  AND l.external_ip = l.public_ip AND a.public_ip = l.public_ip AND b.public_ip = l.public_ip
  AND NOT EXISTS (SELECT FROM panel.exit_lease_address_claims claim
                  WHERE claim.public_ip = l.public_ip AND claim.lease_id <> l.id)
  AND a.version = b.version AND a.version < l.version
  AND n.dedicated = (l.resource_scope = 'dedicated_node')
  AND NOT EXISTS (
      SELECT FROM panel.exit_lease_node_locks other
      WHERE panel.exit_node_key(other.node_id) = panel.exit_node_key(l.node_id) AND other.lease_id <> l.id
        AND (other.dedicated OR n.dedicated)
  )
  AND NOT EXISTS (SELECT FROM panel.exit_lease_cleanups c WHERE c.lease_id = l.id);

-- name: ReadAWGPeerGrant :one
SELECT device_id, owner_id, profile_id, binding_id, entry_node_id, exit_node_id,
       product_id, lease_id, device_revision, delivery_revision, lease_version, version, revoked
FROM panel.exit_lease_awg_grants
WHERE device_id = sqlc.arg(device_id)::uuid;

-- name: CreateAWGPeerGrant :execrows
INSERT INTO panel.exit_lease_awg_grants (
    device_id, owner_id, profile_id, binding_id, entry_node_id, exit_node_id,
    product_id, lease_id, device_revision, delivery_revision, lease_version, version, revoked
) VALUES (
    sqlc.arg(device_id)::uuid, sqlc.arg(owner_id)::uuid, sqlc.arg(profile_id)::uuid, sqlc.arg(binding_id)::uuid,
    sqlc.arg(entry_node_id)::uuid, sqlc.arg(exit_node_id)::uuid, sqlc.arg(product_id)::uuid, sqlc.arg(lease_id)::uuid,
    sqlc.arg(device_revision)::bigint, sqlc.arg(delivery_revision)::bigint, sqlc.arg(lease_version)::bigint, 1, false
)
ON CONFLICT DO NOTHING;

-- name: ReplaceAWGPeerGrant :execrows
UPDATE panel.exit_lease_awg_grants
SET binding_id = sqlc.arg(binding_id)::uuid,
    entry_node_id = sqlc.arg(entry_node_id)::uuid,
    exit_node_id = sqlc.arg(exit_node_id)::uuid,
    product_id = sqlc.arg(product_id)::uuid,
    lease_id = sqlc.arg(lease_id)::uuid,
    device_revision = sqlc.arg(device_revision)::bigint,
    delivery_revision = sqlc.arg(delivery_revision)::bigint,
    lease_version = sqlc.arg(lease_version)::bigint,
    revoked = false,
    version = version + 1
WHERE device_id = sqlc.arg(device_id)::uuid
  AND owner_id = sqlc.arg(owner_id)::uuid AND profile_id = sqlc.arg(profile_id)::uuid
  AND entry_node_id = sqlc.arg(entry_node_id)::uuid AND exit_node_id = sqlc.arg(exit_node_id)::uuid
  AND version = sqlc.arg(expected)::bigint AND version < 9007199254740991;

-- name: RevokeAWGPeerGrant :execrows
UPDATE panel.exit_lease_awg_grants
SET version = version + 1, revoked = true
WHERE device_id = sqlc.arg(device_id)::uuid
  AND version = sqlc.arg(expected)::bigint AND version < 9007199254740991
  AND NOT revoked;

-- name: RevokeAWGProductGrants :exec
UPDATE panel.exit_lease_awg_grants
SET revoked = true, version = version + 1
WHERE product_id = sqlc.arg(product_id)::uuid
  AND owner_id = ANY(sqlc.arg(owners)::uuid[])
  AND NOT revoked;

-- name: ListActiveAWGPeerGrants :many
SELECT device_id, owner_id, profile_id, binding_id, entry_node_id, exit_node_id,
       product_id, lease_id, device_revision, delivery_revision, lease_version, version, revoked
FROM panel.exit_lease_awg_grants
WHERE owner_id = sqlc.arg(owner_id)::uuid AND NOT revoked
ORDER BY product_id, device_id;

-- name: ReadAWGLeaseTarget :one
SELECT node_id, product, user_id
FROM panel.exit_leases
WHERE id = sqlc.arg(id)::uuid AND version = sqlc.arg(version)::bigint
  AND protocol = 'amneziawg' AND resource_scope = 'personal' AND state = 'active';
