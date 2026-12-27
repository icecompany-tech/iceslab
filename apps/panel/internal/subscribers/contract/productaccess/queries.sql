-- name: GetProduct :one
SELECT product_id, version FROM panel.product_access_products WHERE product_id = $1 FOR UPDATE;

-- name: InsertProduct :exec
INSERT INTO panel.product_access_products(product_id, version) VALUES ($1, $2);

-- name: UpdateProduct :execrows
UPDATE panel.product_access_products SET version = $2, updated_at = clock_timestamp()
WHERE product_id = $1 AND version = $3;

-- name: RetireProductBindings :exec
UPDATE panel.product_access_bindings SET active = false, version = $2, updated_at = clock_timestamp()
WHERE product_id = $1 AND active;

-- name: GetBinding :one
SELECT binding_id, product_id, node_id, profile_id, version, active
FROM panel.product_access_bindings WHERE binding_id = $1 FOR UPDATE;

-- name: InsertBinding :exec
INSERT INTO panel.product_access_bindings(binding_id, product_id, node_id, profile_id, version, active)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: UpdateBinding :execrows
UPDATE panel.product_access_bindings
SET node_id = $2, profile_id = $3, version = $4, active = $5, updated_at = clock_timestamp()
WHERE binding_id = $1 AND product_id = $6;

-- name: ListBindings :many
SELECT binding_id, product_id, node_id, profile_id, version, active
FROM panel.product_access_bindings ORDER BY binding_id;

-- name: GetAssignment :one
SELECT id, product_id, user_id, squad_id, version, denied, revoked, lease_id, lease_version, expires_at
FROM panel.product_access_assignments WHERE id = $1 FOR UPDATE;

-- name: InsertAssignment :exec
INSERT INTO panel.product_access_assignments
    (id, product_id, user_id, squad_id, version, denied, revoked, lease_id, lease_version, expires_at)
VALUES ($1, $2, NULLIF($3::uuid, '00000000-0000-0000-0000-000000000000'::uuid),
        NULLIF($4::uuid, '00000000-0000-0000-0000-000000000000'::uuid), $5, $6, $7, $8, $9, $10);

-- name: UpdateAssignment :execrows
UPDATE panel.product_access_assignments
SET version = $2, denied = $3, revoked = $4, lease_id = $5, lease_version = $6,
    expires_at = $7, updated_at = clock_timestamp()
WHERE id = $1 AND version = $8 AND product_id = $9
  AND user_id IS NOT DISTINCT FROM NULLIF($10::uuid, '00000000-0000-0000-0000-000000000000'::uuid)
  AND squad_id IS NOT DISTINCT FROM NULLIF($11::uuid, '00000000-0000-0000-0000-000000000000'::uuid)
  AND NOT revoked;

-- name: ListAssignments :many
SELECT id, product_id, user_id, squad_id, version, denied, revoked, lease_id, lease_version, expires_at
FROM panel.product_access_assignments ORDER BY id;

-- name: ListProducts :many
SELECT product_id, version FROM panel.product_access_products ORDER BY product_id;

-- name: LockProductAccess :exec
SELECT pg_advisory_xact_lock(hashtextextended('iceslab.product-access', 0));

-- name: TryLockProductAccess :one
SELECT pg_try_advisory_xact_lock(hashtextextended('iceslab.product-access', 0))::boolean;

-- name: ResolveDirectXrayBindings :many
SELECT b.id AS binding_id, b.profile_id, b.node_id
FROM profile_node_bindings b
JOIN profiles p ON p.id = b.profile_id
JOIN nodes n ON n.id = b.node_id
WHERE b.id = ANY(sqlc.arg(binding_ids)::uuid[])
  AND b.enabled AND p.enabled AND p.protocol = 'xray'
  AND COALESCE(p.engine, '') IN ('', 'xray') AND n.deleted_at IS NULL
  AND NOT EXISTS (
      SELECT 1
      FROM cascade_position_nodes cpn
      JOIN cascade_positions cp ON cp.id = cpn.position_id
      JOIN cascades c ON c.id = cp.cascade_id
      WHERE cp.position = 0 AND c.enabled AND cpn.node_id = b.node_id
  )
ORDER BY b.id;

-- name: LockSharedDirect :one
-- Hold one permitted host and its exact direct Xray binding through assignment.
SELECT h.id
FROM profile_node_bindings b
JOIN profiles p ON p.id = b.profile_id
JOIN nodes n ON n.id = b.node_id
JOIN hosts h ON h.binding_id = b.id
WHERE b.id = sqlc.arg(binding_id)::uuid
  AND b.node_id = sqlc.arg(node_id)::uuid
  AND b.profile_id = sqlc.arg(profile_id)::uuid
  AND b.enabled AND p.enabled AND p.protocol = 'xray'
  AND COALESCE(p.engine, '') IN ('', 'xray')
  AND n.deleted_at IS NULL AND n.status IN ('online', 'degraded')
  AND h.enabled
  AND (COALESCE(cardinality(sqlc.arg(allowed_hosts)::uuid[]), 0) = 0
       OR h.id = ANY(sqlc.arg(allowed_hosts)::uuid[]))
  AND NOT EXISTS (
      SELECT 1
      FROM cascade_position_nodes cpn
      JOIN cascade_positions cp ON cp.id = cpn.position_id
      JOIN cascades c ON c.id = cp.cascade_id
      WHERE cp.position = 0 AND c.enabled AND cpn.node_id = b.node_id
  )
ORDER BY h.id
LIMIT 1
FOR SHARE OF b, p, n, h;

-- name: CurrentDirectXrayBindings :many
SELECT b.id AS binding_id
FROM profile_node_bindings b
JOIN profiles p ON p.id = b.profile_id
JOIN nodes n ON n.id = b.node_id
WHERE b.id = ANY(sqlc.arg(binding_ids)::uuid[])
  AND b.enabled AND p.enabled AND p.protocol = 'xray'
  AND COALESCE(p.engine, '') IN ('', 'xray') AND n.deleted_at IS NULL
  AND NOT EXISTS (
      SELECT 1
      FROM cascade_position_nodes cpn
      JOIN cascade_positions cp ON cp.id = cpn.position_id
      JOIN cascades c ON c.id = cp.cascade_id
      WHERE cp.position = 0 AND c.enabled AND cpn.node_id = b.node_id
  )
ORDER BY b.id;

-- name: ResolveProductTarget :one
SELECT EXISTS (SELECT 1 FROM panel.product_access_products WHERE product_id = sqlc.arg(product_id)::uuid) AS product_exists,
       EXISTS (SELECT 1 FROM users WHERE id = sqlc.arg(user_id)::uuid AND deleted_at IS NULL) AS user_exists,
       EXISTS (SELECT 1 FROM groups WHERE id = sqlc.arg(squad_id)::uuid) AS squad_exists;

-- name: AffectedProductAccessUsers :many
WITH affected AS (
    SELECT a.user_id
    FROM panel.product_access_assignments a
    JOIN panel.product_access_bindings b ON b.product_id = a.product_id AND b.active
    WHERE b.node_id = ANY(sqlc.arg(node_ids)::uuid[]) AND NOT a.revoked
    UNION
    SELECT gm.user_id
    FROM panel.product_access_assignments a
    JOIN panel.product_access_bindings b ON b.product_id = a.product_id AND b.active
    JOIN group_members gm ON gm.group_id = a.squad_id
    WHERE b.node_id = ANY(sqlc.arg(node_ids)::uuid[]) AND NOT a.revoked
    UNION SELECT id FROM users WHERE cardinality(sqlc.arg(node_ids)::uuid[]) > 0
    UNION SELECT unnest(sqlc.arg(user_ids)::uuid[])
    UNION SELECT gm.user_id FROM group_members gm WHERE gm.group_id = ANY(sqlc.arg(squad_ids)::uuid[])
)
SELECT DISTINCT user_id FROM affected WHERE user_id IS NOT NULL ORDER BY user_id;

-- name: ReadPersonalSourceIdentity :one
SELECT xray_uuid
FROM users
WHERE id = sqlc.arg(user_id)::uuid AND status = 'active'
  AND deleted_at IS NULL AND sub_revoked_at IS NULL
  AND (expire_at IS NULL OR expire_at > sqlc.arg(as_of)::timestamptz);

-- name: ListPersonalReceipts :many
-- Stale acknowledgements are kept for agent cleanup; consumers must revalidate.
SELECT assignment_id, binding_id, user_id, node_id, lease_id, xray_uuid, address_id,
       assignment_version, binding_version, lease_version, revision, expires_at, pending
FROM panel.product_access_personal_receipts
WHERE active
ORDER BY user_id, node_id;

-- name: PutPersonalReceipt :execrows
INSERT INTO panel.product_access_personal_receipts
    (user_id, node_id, revision, active, pending, assignment_id, binding_id, lease_id, xray_uuid, address_id,
     assignment_version, binding_version, lease_version, expires_at)
SELECT u.id, n.id, sqlc.arg(revision)::bigint, true, sqlc.arg(pending)::boolean, a.id, b.binding_id, a.lease_id, u.xray_uuid,
       sqlc.arg(address_id)::uuid, a.version, b.version, a.lease_version, sqlc.arg(expires_at)::bigint
FROM panel.product_access_assignments a
JOIN panel.product_access_bindings b ON b.product_id = a.product_id
JOIN users u ON u.id = a.user_id
JOIN profile_node_bindings pnb ON pnb.id = b.binding_id AND pnb.node_id = b.node_id AND pnb.profile_id = b.profile_id
JOIN profiles p ON p.id = pnb.profile_id
JOIN nodes n ON n.id = pnb.node_id
CROSS JOIN LATERAL (SELECT to_timestamp(sqlc.arg(expires_at)::double precision / 1000) AS until) expiry
WHERE a.id = sqlc.arg(assignment_id)::uuid AND a.version = sqlc.arg(assignment_version)::bigint
  AND NOT a.revoked AND NOT a.denied AND a.squad_id IS NULL
  AND b.binding_id = sqlc.arg(binding_id)::uuid AND b.version = sqlc.arg(binding_version)::bigint AND b.active
  AND u.id = sqlc.arg(user_id)::uuid AND u.xray_uuid = sqlc.arg(xray_uuid)::uuid
  AND u.status = 'active' AND u.deleted_at IS NULL AND u.sub_revoked_at IS NULL
  AND (u.expire_at IS NULL OR u.expire_at >= expiry.until)
  -- The zero Go time is the stored sentinel for no assignment deadline.
  AND (a.expires_at = TIMESTAMPTZ '0001-01-01 00:00:00+00' OR a.expires_at >= expiry.until)
  AND n.id = sqlc.arg(node_id)::uuid AND n.deleted_at IS NULL AND n.status IN ('online', 'degraded')
  AND pnb.enabled AND p.enabled AND p.protocol = 'xray' AND COALESCE(p.engine, '') IN ('', 'xray')
  AND COALESCE(
      (CASE WHEN jsonb_typeof(p.config) = 'object' THEN p.config ELSE '{}'::jsonb END ||
       CASE WHEN jsonb_typeof(pnb.overrides) = 'object' THEN pnb.overrides ELSE '{}'::jsonb END)->>'subprotocol', 'vless') = 'vless'
  AND a.lease_id = sqlc.arg(lease_id)::uuid AND a.lease_version = sqlc.arg(lease_version)::bigint
  -- Keep both proofs locked through pending and final receipt writes. The
  -- shared reservation alone never authorizes an ordinary or private grant.
  AND CASE WHEN sqlc.arg(shared_ticket)::boolean THEN EXISTS (
      SELECT FROM panel.shared_exit_assignments sa
      JOIN panel.shared_exit_candidates sc ON sc.pool_id = sa.pool_id AND sc.candidate_id = sa.candidate_id
      JOIN panel.shared_exit_pools sp ON sp.pool_id = sa.pool_id
      JOIN group_members gm ON gm.group_id::text = sa.squad_id AND gm.user_id = u.id
      JOIN group_profiles gp ON gp.group_id = gm.group_id AND gp.profile_id = b.profile_id
      JOIN hosts sh ON sh.binding_id = b.binding_id AND sh.enabled
      WHERE sa.product = a.product_id::text AND sa.user_id = u.id::text
        AND sc.node_id = n.id::text AND sc.candidate_id = sqlc.arg(address_id)::uuid::text
        AND sc.healthy AND sc.confirmed AND sp.revision >= a.lease_version
        AND n.cores @> '{"personalSourceV1":true,"sharedSourceV1":true}'::jsonb
        AND u.enabled_protocols @> '["xray"]'::jsonb
        AND (NOT EXISTS (SELECT FROM group_hosts gh WHERE gh.group_id = gm.group_id)
             OR EXISTS (SELECT FROM group_hosts gh WHERE gh.group_id = gm.group_id AND gh.host_id = sh.id))
      FOR SHARE OF sa, sc, sp, gm, gp, sh
  ) ELSE EXISTS (
      SELECT FROM panel.exit_leases l
      WHERE l.id = a.lease_id AND l.version = a.lease_version AND l.user_id = u.id::text AND l.product = a.product_id::text
        AND l.node_id = n.id::text AND l.owner_id = u.id::text AND l.state = 'active'
        AND l.protocol = 'xray' AND l.resource_scope = 'personal'
        AND l.candidate_id = sqlc.arg(address_id)::uuid::text AND l.expires_at >= expiry.until
      FOR SHARE OF l
  ) END
  AND expiry.until > clock_timestamp()
  AND (sqlc.arg(pending)::boolean OR EXISTS (
      SELECT FROM panel.product_access_personal_receipts old
      WHERE old.user_id = u.id AND old.node_id = n.id AND old.active AND old.pending AND NOT old.invalidated
        AND old.revision = sqlc.arg(revision)::bigint
  ))
  AND EXISTS (
      SELECT FROM group_members m
      JOIN group_profiles g ON g.group_id = m.group_id AND g.profile_id = b.profile_id
      JOIN hosts h ON h.binding_id = b.binding_id AND h.enabled
      WHERE m.user_id = u.id AND (
          NOT EXISTS (SELECT FROM group_hosts gh WHERE gh.group_id = m.group_id)
          OR EXISTS (SELECT FROM group_hosts gh WHERE gh.group_id = m.group_id AND gh.host_id = h.id)
      )
  )
  AND NOT EXISTS (
      SELECT FROM panel.product_access_assignments other
      WHERE other.product_id = a.product_id AND other.id <> a.id AND NOT other.revoked
        AND (other.expires_at = TIMESTAMPTZ '0001-01-01 00:00:00+00' OR other.expires_at > clock_timestamp())
        AND ((other.user_id = u.id AND (other.denied OR other.lease_version > 0))
             OR (other.denied AND EXISTS (SELECT FROM group_members m WHERE m.user_id = u.id AND m.group_id = other.squad_id)))
  )
  AND NOT EXISTS (
      SELECT FROM cascade_hops h WHERE h.node_id = n.id
      UNION ALL
      SELECT FROM cascade_position_nodes cpn WHERE cpn.node_id = n.id
      UNION ALL
      SELECT FROM cascade_direction_nodes cdn WHERE cdn.node_id = n.id
  )
FOR SHARE OF a, b, u, pnb, p, n
ON CONFLICT (user_id, node_id) DO UPDATE
SET revision = EXCLUDED.revision, active = true, pending = EXCLUDED.pending, invalidated = false,
    assignment_id = EXCLUDED.assignment_id, binding_id = EXCLUDED.binding_id,
    lease_id = EXCLUDED.lease_id, xray_uuid = EXCLUDED.xray_uuid, address_id = EXCLUDED.address_id,
    assignment_version = EXCLUDED.assignment_version, binding_version = EXCLUDED.binding_version,
    lease_version = EXCLUDED.lease_version, expires_at = EXCLUDED.expires_at
WHERE (EXCLUDED.pending AND product_access_personal_receipts.revision < EXCLUDED.revision)
   OR (product_access_personal_receipts.revision = EXCLUDED.revision
       AND product_access_personal_receipts.active AND product_access_personal_receipts.pending
       AND NOT product_access_personal_receipts.invalidated AND NOT EXCLUDED.pending
       AND (product_access_personal_receipts.assignment_id, product_access_personal_receipts.binding_id,
            product_access_personal_receipts.lease_id, product_access_personal_receipts.xray_uuid,
            product_access_personal_receipts.address_id, product_access_personal_receipts.assignment_version,
            product_access_personal_receipts.binding_version, product_access_personal_receipts.lease_version,
            product_access_personal_receipts.expires_at)
         = (EXCLUDED.assignment_id, EXCLUDED.binding_id, EXCLUDED.lease_id, EXCLUDED.xray_uuid, EXCLUDED.address_id,
            EXCLUDED.assignment_version, EXCLUDED.binding_version, EXCLUDED.lease_version, EXCLUDED.expires_at));

-- name: DropPersonalReceipt :exec
-- Retain only the fence after the agent acknowledges a removal.
INSERT INTO panel.product_access_personal_receipts
    (user_id, node_id, revision, active, pending, assignment_id, binding_id, lease_id, xray_uuid, address_id,
     assignment_version, binding_version, lease_version, expires_at)
VALUES (sqlc.arg(user_id), sqlc.arg(node_id), sqlc.arg(through_revision), false, false,
    '00000000-0000-0000-0000-000000000000', '00000000-0000-0000-0000-000000000000',
    '00000000-0000-0000-0000-000000000000', '00000000-0000-0000-0000-000000000000',
    '00000000-0000-0000-0000-000000000000', 0, 0, 0, 0)
ON CONFLICT (user_id, node_id) DO UPDATE
SET revision = EXCLUDED.revision, active = false, pending = false, invalidated = false,
    assignment_id = EXCLUDED.assignment_id, binding_id = EXCLUDED.binding_id,
    lease_id = EXCLUDED.lease_id, xray_uuid = EXCLUDED.xray_uuid, address_id = EXCLUDED.address_id,
    assignment_version = 0, binding_version = 0, lease_version = 0, expires_at = 0
WHERE product_access_personal_receipts.revision <= EXCLUDED.revision;

-- name: InvalidatePersonalReceipt :exec
-- Keep the command details for withdrawal, but do not accept its ACK again.
UPDATE panel.product_access_personal_receipts
SET pending = true, invalidated = true, revision = sqlc.arg(through_revision),
    -- A withdrawal can time out. Never mistake its pending fence for a
    -- still-live ACK hidden by roster recovery, even on a later retry.
    expires_at = CASE WHEN sqlc.arg(withdrawal)::boolean
        THEN LEAST(expires_at, floor(extract(epoch FROM clock_timestamp()) * 1000)::bigint)
        ELSE expires_at END
WHERE user_id = sqlc.arg(user_id) AND node_id = sqlc.arg(node_id)
  AND active AND revision <= sqlc.arg(through_revision);

-- name: PersonalReceiptRecovering :one
SELECT EXISTS (
    SELECT FROM panel.product_access_personal_receipts
    WHERE user_id = sqlc.arg(user_id) AND node_id = sqlc.arg(node_id)
      AND revision = sqlc.arg(revision) AND active AND pending AND invalidated
      AND expires_at > floor(extract(epoch FROM clock_timestamp()) * 1000)::bigint
);

-- name: AWGProductDenied :one
SELECT EXISTS (
    SELECT 1
    FROM panel.product_access_assignments a
    WHERE a.product_id = sqlc.arg(product_id)::uuid
      AND a.denied AND NOT a.revoked
      AND (a.expires_at = TIMESTAMPTZ '0001-01-01 00:00:00+00' OR a.expires_at > sqlc.arg(at_time)::timestamptz)
      AND (
          a.user_id = sqlc.arg(user_id)::uuid
          OR EXISTS (
              SELECT 1
              FROM group_members m
              WHERE m.group_id = a.squad_id AND m.user_id = sqlc.arg(user_id)::uuid
          )
      )
) AS denied;
