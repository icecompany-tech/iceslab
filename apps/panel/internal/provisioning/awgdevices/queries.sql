-- name: ReadAWGDevice :one
SELECT device_id, owner_id, profile_id, public_key, peer_ip, revision, revoked, psk_sha256, owner_version
FROM panel.awg_devices
WHERE device_id = sqlc.arg(device_id)
  AND owner_version = panel.awg_owner_version(owner_id);

-- name: AWGOwnerVersion :one
SELECT panel.awg_owner_version(sqlc.arg(owner_id)::uuid)::bigint AS owner_version;

-- name: StaleAWGReceipt :one
SELECT EXISTS (
    SELECT FROM panel.awg_devices d
    WHERE d.device_id=ANY(sqlc.arg(devices)::uuid[])
      AND d.owner_id=sqlc.arg(owner_id)::uuid
      AND d.owner_version IS DISTINCT FROM panel.awg_owner_version(d.owner_id)
);

-- name: InsertAWGDevice :one
INSERT INTO panel.awg_devices (device_id, owner_id, profile_id, public_key, peer_ip, psk_sha256, owner_version)
VALUES (sqlc.arg(device_id), sqlc.arg(owner_id), sqlc.arg(profile_id), sqlc.arg(public_key), sqlc.arg(peer_ip), sqlc.arg(psk_sha256), panel.awg_owner_version(sqlc.arg(owner_id)::uuid))
ON CONFLICT DO NOTHING
RETURNING device_id, owner_id, profile_id, public_key, peer_ip, revision, revoked, psk_sha256, owner_version;

-- name: RevokeAWGDevice :one
UPDATE panel.awg_devices
SET revision = revision + 1, revoked = true
WHERE device_id = sqlc.arg(device_id) AND owner_id = sqlc.arg(owner_id)
  AND profile_id = sqlc.arg(profile_id) AND revision = sqlc.arg(expected_revision)
  AND NOT revoked AND owner_version = panel.awg_owner_version(owner_id)
RETURNING device_id, owner_id, profile_id, public_key, peer_ip, revision, revoked, psk_sha256, owner_version;

-- name: ListActiveAWGDevices :many
SELECT device_id, owner_id, profile_id, public_key, peer_ip, revision, revoked, psk_sha256, owner_version
FROM panel.awg_devices
WHERE owner_id = sqlc.arg(owner_id) AND profile_id = sqlc.arg(profile_id) AND NOT revoked
  AND owner_version = panel.awg_owner_version(owner_id)
ORDER BY device_id;


-- name: AWGDeviceSetVersion :one
-- Each retained tombstone contributes two, so each successful mutation
-- advances the owner/profile version exactly once.
SELECT coalesce(sum(CASE WHEN owner_version = panel.awg_owner_version(owner_id) THEN revision ELSE 2 END), 0)::bigint
FROM panel.awg_devices
WHERE owner_id = sqlc.arg(owner_id) AND profile_id = sqlc.arg(profile_id);

-- name: MarkAWGWriter :exec
SELECT set_config('iceslab.awg_psk_writer', 'v1', true),
       set_config('iceslab.awg_owner_writer', 'v1', true),
       set_config('iceslab.awg_lease_writer','v3',true);

-- name: ClaimAWGLeaseProtocol :exec
INSERT INTO panel.awg_node_protocols(node_id,leased)
VALUES ($1,true)
ON CONFLICT DO NOTHING;

-- name: AWGLeaseRequired :one
SELECT EXISTS (SELECT FROM panel.awg_node_protocols WHERE node_id=$1 AND leased);

-- name: EnrollAWGLeaseBinding :exec
INSERT INTO panel.awg_binding_modes(binding_id,node_id,profile_id,leased)
VALUES ($1,$2,$3,true)
ON CONFLICT DO NOTHING;

-- name: AWGLeaseBinding :one
SELECT EXISTS (SELECT FROM panel.awg_binding_modes
   WHERE binding_id=$1 AND node_id=$2 AND profile_id=$3 AND leased);

-- name: StageAWGLease :one
-- The request digest and new deadline are durable before transport.
-- Renewal is a CAS on the previous receipt, not a change of roster.
UPDATE panel.awg_deliveries
SET phase='applying', touched_at=clock_timestamp(),
    lease_pending_until=sqlc.arg(pending)::bigint, lease_digest=sqlc.arg(digest)::text,
    lease_attempt=lease_attempt+1
WHERE binding_id=sqlc.arg(binding_id) AND owner_id=sqlc.arg(owner_id)
  AND revision=sqlc.arg(revision) AND leased AND NOT reduction_requested
  AND sqlc.arg(pending)::bigint>extract(epoch FROM clock_timestamp())
  AND ((sqlc.arg(previous)::bigint=0 AND phase='applying' AND lease_pending_until=0)
      OR (phase='active' AND lease_expires_at=sqlc.arg(previous)::bigint
           AND lease_expires_at>extract(epoch FROM clock_timestamp())
           AND lease_attempt=sqlc.arg(expected_attempt)::bigint AND lease_expires_at<sqlc.arg(pending)::bigint))
RETURNING lease_attempt;

-- name: BeginAWGDelivery :one
INSERT INTO panel.awg_deliveries (binding_id,owner_id,node_id,profile_id,revision,phase,applying_device,leased)
VALUES ($1,$2,$3,$4,1,'applying',sqlc.arg(applying_device)::uuid,sqlc.arg(leased)::boolean)
ON CONFLICT (binding_id,owner_id) DO UPDATE
SET revision=awg_deliveries.revision+1,phase='applying',touched_at=clock_timestamp(),
    applying_device=excluded.applying_device,reduction_requested=false
WHERE awg_deliveries.phase IN ('active','withdrawn')
  AND awg_deliveries.leased=excluded.leased
  AND (NOT awg_deliveries.leased OR awg_deliveries.phase='withdrawn'
       OR awg_deliveries.lease_expires_at>extract(epoch FROM clock_timestamp()))
  AND awg_deliveries.node_id=excluded.node_id AND awg_deliveries.profile_id=excluded.profile_id
RETURNING revision;

-- name: LockAWGReceiptDevices :many
-- Called after the provisional receipt UPDATE, before reading the final roster.
-- Keep any concurrent revocation ordered before or after the committed receipt.
SELECT device_id FROM panel.awg_devices
WHERE owner_id=sqlc.arg(owner_id) AND profile_id=sqlc.arg(profile_id)
  AND device_id=ANY(sqlc.arg(device_ids)::uuid[])
ORDER BY device_id
FOR SHARE;

-- name: FinishAWGDelivery :execrows
WITH writer AS MATERIALIZED (SELECT set_config('iceslab.awg_lease_writer','v3',true))
UPDATE panel.awg_deliveries
SET phase=CASE phase WHEN 'applying' THEN 'active' ELSE 'withdrawn' END,touched_at=clock_timestamp(),
    applying_device=NULL, reduction_requested=false, confirmed_devices=$5, binding_digest=$6, next_check_at=clock_timestamp() + interval '20 seconds',
    lease_expires_at=lease_pending_until,lease_pending_until=0
FROM writer
WHERE binding_id=$1 AND owner_id=$2 AND revision=$3 AND phase=$4
  AND lease_attempt=sqlc.arg(expected_attempt)::bigint
  AND (NOT leased OR phase='withdrawing' OR
      (lease_digest=sqlc.arg(expected_digest)::text
       AND lease_pending_until=sqlc.arg(expected_until)::bigint
       AND lease_pending_until>extract(epoch FROM clock_timestamp())));

-- name: FenceAWGDelivery :one
WITH writer AS MATERIALIZED (SELECT set_config('iceslab.awg_lease_writer','v3',true))
UPDATE panel.awg_deliveries
SET phase='withdrawing',revision=revision+1,touched_at=clock_timestamp(),
    lease_digest='',lease_pending_until=0,lease_expires_at=0,
    next_check_at=clock_timestamp() + interval '20 seconds'
FROM writer
WHERE binding_id=$1 AND owner_id=$2 AND revision=$3 AND lease_attempt=sqlc.arg(expected_attempt)::bigint AND phase IN ('active','applying')
  AND (phase=$4 OR (sqlc.arg(include_committed)::boolean AND $4='applying' AND phase='active'))
RETURNING revision;

-- name: ReadAWGDelivery :one
SELECT * FROM panel.awg_deliveries WHERE binding_id=$1 AND owner_id=$2;

-- name: PendingAWGWithdrawals :many
SELECT * FROM panel.awg_deliveries
WHERE phase='withdrawing' OR (phase='applying' AND touched_at < clock_timestamp()-interval '2 minutes')
ORDER BY touched_at,binding_id,owner_id;

-- name: RefreshAWGDelivery :one
UPDATE panel.awg_deliveries SET revision=revision+1,touched_at=clock_timestamp(),lease_pending_until=0,reduction_requested=false
WHERE binding_id=$1 AND owner_id=$2 AND revision=$3 AND phase='applying'
RETURNING revision;

-- name: ClaimDueAWGDelivery :one
-- Claim one item at a time. A process dying after the claim cannot strand
-- the remaining batch. The revision CAS protects against competing grants.
WITH writer AS MATERIALIZED (
    SELECT set_config('iceslab.awg_owner_writer', 'v1', true),set_config('iceslab.awg_lease_writer','v3',true)
), candidate AS (
    SELECT d.binding_id,d.owner_id FROM panel.awg_deliveries d
    WHERE d.phase <> 'withdrawn' AND d.next_check_at <= now()
      AND (d.leased AND d.phase = 'active'
           AND d.lease_expires_at > extract(epoch FROM statement_timestamp())) = sqlc.arg(live_leases)::boolean
      AND (d.phase <> 'applying' OR d.reduction_requested
           OR (d.leased AND d.lease_pending_until<=extract(epoch FROM clock_timestamp())) OR d.touched_at < now() - interval '2 minutes')
    ORDER BY CASE WHEN sqlc.arg(live_leases)::boolean THEN d.lease_expires_at END,
             d.next_check_at,d.binding_id,d.owner_id
    LIMIT 1 FOR UPDATE SKIP LOCKED
)
UPDATE panel.awg_deliveries d SET next_check_at=clock_timestamp() + interval '20 seconds'
FROM candidate c, writer WHERE d.binding_id=c.binding_id AND d.owner_id=c.owner_id
RETURNING d.*;

-- name: BeginAWGReduction :one
UPDATE panel.awg_deliveries SET phase='applying',revision=revision+1,touched_at=clock_timestamp(),
    applying_device=NULL,lease_pending_until=0,reduction_requested=false
WHERE binding_id=$1 AND owner_id=$2 AND revision=$3
  AND lease_attempt=sqlc.arg(expected_attempt)::bigint
  AND (NOT leased OR lease_expires_at>extract(epoch FROM clock_timestamp()))
  AND (phase='active' OR (phase='applying' AND reduction_requested))
RETURNING revision;

-- name: ClaimAWGOwnerIssue :execrows
INSERT INTO panel.awg_owner_issues (operation_id)
VALUES ($1) ON CONFLICT DO NOTHING;

-- name: PruneAWGOwnerIssues :exec
DELETE FROM panel.awg_owner_issues
WHERE operation_id IN (
    SELECT operation_id FROM panel.awg_owner_issues
    WHERE accepted_at < clock_timestamp() - interval '1 day'
    ORDER BY accepted_at LIMIT 64 FOR UPDATE SKIP LOCKED
);

-- name: ScheduleAWGOwnerReduction :exec
-- Match the receipt lock order (delivery before device). An applying row
-- checks its entire roster again before accepting the receipt.
WITH affected AS MATERIALIZED (
    SELECT r.binding_id, r.owner_id, r.phase, r.confirmed_devices, r.applying_device FROM panel.awg_deliveries r
    WHERE r.owner_id = sqlc.arg(owner_id) AND r.profile_id = sqlc.arg(profile_id)
    ORDER BY r.binding_id FOR UPDATE
)
UPDATE panel.awg_deliveries AS d SET next_check_at = LEAST(d.next_check_at, 'epoch'::timestamptz),
    reduction_requested = a.phase = 'applying'
FROM affected AS a WHERE (d.binding_id,d.owner_id)=(a.binding_id,a.owner_id)
    AND a.phase IN ('active','applying')
    AND (sqlc.arg(device_id)::uuid = ANY(a.confirmed_devices)
      OR (a.phase='applying' AND (a.applying_device IS NULL OR a.applying_device=sqlc.arg(device_id)::uuid)));

-- name: ListAWGDeviceProfiles :many
SELECT DISTINCT d.owner_id, d.profile_id
FROM panel.awg_devices d
WHERE d.owner_version > 0
  AND (sqlc.arg(owner_id)::uuid = '00000000-0000-0000-0000-000000000000'::uuid
       OR d.owner_id = sqlc.arg(owner_id)::uuid)
  AND NOT EXISTS (
      SELECT 1 FROM public.amneziawg_peers p
      WHERE p.user_id = d.owner_id AND p.profile_id = d.profile_id
  )
ORDER BY d.owner_id, d.profile_id;

-- name: ListAWGPeerTargets :many
SELECT r.node_id, r.binding_id, d.revision AS device_revision, r.revision AS delivery_revision
FROM panel.awg_devices d
JOIN panel.awg_deliveries r ON r.owner_id = d.owner_id AND r.profile_id = d.profile_id
WHERE d.device_id = sqlc.arg(device_id)::uuid
  AND d.owner_id = sqlc.arg(owner_id)::uuid
  AND d.profile_id = sqlc.arg(profile_id)::uuid
  AND d.owner_version = panel.awg_owner_version(d.owner_id)
  AND NOT d.revoked
  AND r.phase <> 'withdrawn'
  AND (d.device_id = ANY(r.confirmed_devices) OR d.device_id = r.applying_device)
ORDER BY r.binding_id
LIMIT 2;
