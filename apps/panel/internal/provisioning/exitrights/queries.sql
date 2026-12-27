-- name: GetExitLease :one
SELECT id, operation_key, version, state, user_id, squad_id, pool_id, product, protocol,
       candidate_id, node_id, host(public_ip) AS public_ip, COALESCE(host(external_ip), ''::text) AS external_ip, expires_at, ttl_nanos,
       quarantine_until, quarantine_nanos, request_digest, resource_scope, owner_id, group_id,
       candidate_weight, candidate_capacity, candidate_healthy, candidate_confirmed, candidate_state
FROM panel.exit_leases WHERE id = $1 FOR UPDATE;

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
           AND node_id = sqlc.arg(node_id)::text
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
       group_id, weight, capacity, soft_limit, healthy, confirmed
FROM panel.shared_exit_candidates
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
          OR (l.resource_scope = 'dedicated_node' AND l.node_id = sqlc.arg(node_id)::text)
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

-- name: ClearSharedAssignments :exec
DELETE FROM panel.shared_exit_assignments
WHERE pool_id = sqlc.arg(pool_id)::text;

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
SELECT lease_id, dedicated FROM panel.exit_lease_node_locks WHERE node_id = $1 FOR UPDATE;

-- name: LockExitLeaseNodeAdvisory :exec
SELECT pg_advisory_xact_lock(hashtextextended('iceslab.exit_lease.node.' || $1, 0));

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
  AND a.version = b.version AND a.version < l.version
  AND n.dedicated = (l.resource_scope = 'dedicated_node')
  AND NOT EXISTS (
      SELECT FROM panel.exit_lease_node_locks other
      WHERE other.node_id = l.node_id AND other.lease_id <> l.id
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
