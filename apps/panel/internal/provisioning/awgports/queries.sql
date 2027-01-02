-- name: LockAWGPortAuthority :one
-- Freeze the exact receipt, owner grant, route, lease and exit until the
-- reservation commits. Never wait behind a writer in the reverse order.
SELECT g.exit_node_id, g.lease_id, n.address, n.cores, n.chain_status, (n.chain_sent_at IS NOT NULL)::boolean AS chain_expected,
       host(l.public_ip)::text AS public_ip, l.candidate_id
FROM panel.exit_lease_awg_grants g
JOIN panel.awg_devices d ON d.device_id=g.device_id AND NOT d.revoked
JOIN panel.awg_deliveries a ON a.binding_id=g.binding_id AND a.owner_id=g.owner_id
JOIN panel.native_gre_journal j ON j.link_id=sqlc.arg(link_id)::uuid
JOIN panel.native_gre_awg b ON b.link_id=j.link_id AND b.revision=j.revision
JOIN panel.native_gre_pairs p ON p.pair_id=sqlc.arg(pair_id)::uuid AND p.approved
JOIN panel.exit_leases l ON l.id=g.lease_id AND l.version=g.lease_version
JOIN nodes n ON n.id=g.exit_node_id
WHERE g.device_id=sqlc.arg(device_id)::uuid AND g.version=sqlc.arg(grant_version)::bigint AND NOT g.revoked
 AND d.revision=g.device_revision AND d.owner_id=g.owner_id AND d.profile_id=g.profile_id
 AND a.phase='active' AND a.revision=sqlc.arg(delivery_revision)::bigint
 AND a.node_id=g.entry_node_id AND a.profile_id=g.profile_id
 AND j.status='active' AND j.revision=sqlc.arg(route_revision)::bigint
 AND j.valid_until>clock_timestamp()+interval '500 milliseconds'
 AND l.state='active' AND l.expires_at>clock_timestamp()
 AND n.status IN ('online','degraded') AND n.deleted_at IS NULL
FOR SHARE OF g,d,a,j,b,p,l,n NOWAIT;

-- name: CheckAWGPortListeners :one
-- Bindings and service listeners do not have a per-address ownership
-- contract. Protect their ports on the entire exit, including legacy hops.
WITH hops AS (
 SELECT h.node_id,h.link_config,
  lag(h.link_config) OVER(PARTITION BY h.cascade_id ORDER BY h.position) AS previous,
  row_number() OVER(PARTITION BY h.cascade_id ORDER BY h.position) AS ord
 FROM cascade_hops h
 WHERE EXISTS (SELECT FROM cascade_hops t WHERE t.node_id=sqlc.arg(node_id)::uuid AND t.cascade_id=h.cascade_id)
), listeners AS (
 SELECT l.port,l.config->>'protocol' AS proto FROM cascade_links l WHERE l.to_node_id=sqlc.arg(node_id)
 UNION ALL SELECT t.port,'hy2' FROM cascade_tunnels t WHERE t.to_node_id=sqlc.arg(node_id)
 UNION ALL SELECT (previous->>'port')::integer,previous->>'protocol' FROM hops WHERE node_id=sqlc.arg(node_id) AND ord>1
 UNION ALL SELECT (link_config->>'port')::integer,link_config->>'protocol' FROM hops WHERE node_id=sqlc.arg(node_id) AND ord>1
)
SELECT EXISTS (
 SELECT FROM profile_node_bindings b
 JOIN profiles p ON p.id=b.profile_id
 WHERE b.node_id=sqlc.arg(node_id) AND (b.transport::text=sqlc.arg(transport)::text OR p.protocol='shadowsocks')
 AND (b.port BETWEEN sqlc.arg(first_port)::int AND sqlc.arg(last_port)::int OR b.public_port BETWEEN sqlc.arg(first_port) AND sqlc.arg(last_port)
 OR EXISTS(SELECT FROM hosts h WHERE h.binding_id=b.id AND h.port_override BETWEEN sqlc.arg(first_port) AND sqlc.arg(last_port)))
 UNION ALL SELECT FROM listeners WHERE port BETWEEN sqlc.arg(first_port) AND sqlc.arg(last_port)
 AND CASE WHEN proto='shadowsocks' THEN true WHEN proto IN ('hy2','tuic') THEN sqlc.arg(transport)='udp' ELSE sqlc.arg(transport)='tcp' END
)::boolean AS occupied;

-- name: ReadAWGPort :one
SELECT phase,revision FROM panel.awg_port_reservations WHERE id=sqlc.arg(id) AND device_id=sqlc.arg(device_id);

-- name: ReadAWGPortPreparation :one
-- Discovery only. ReplayAWGPort locks and matches the complete row after authorization.
SELECT proof FROM panel.awg_port_reservations
WHERE id=sqlc.arg(id)::uuid AND device_id=sqlc.arg(device_id)::uuid
 AND phase='reserved' AND revision=sqlc.arg(expected)::bigint;

-- name: ReserveAWGPort :one
INSERT INTO panel.awg_port_reservations
(id,device_id,lease_id,exit_node_id,public_ip,local_ip,transport,first_port,last_port,peer_first,proof,phase,revision,created_at,updated_at)
VALUES (sqlc.arg(id),sqlc.arg(device_id),sqlc.arg(lease_id),sqlc.arg(exit_node_id),sqlc.arg(public_addr)::text::inet,sqlc.arg(local_addr)::text::inet,
 sqlc.arg(transport),sqlc.arg(first_port),sqlc.arg(last_port),sqlc.arg(peer_first),sqlc.arg(proof),'reserved',1,clock_timestamp(),clock_timestamp())
ON CONFLICT (id) DO NOTHING
RETURNING revision;

-- name: ReplayAWGPort :one
SELECT revision FROM panel.awg_port_reservations
WHERE id=sqlc.arg(id) AND device_id=sqlc.arg(device_id) AND lease_id=sqlc.arg(lease_id) AND exit_node_id=sqlc.arg(exit_node_id)
 AND public_ip=sqlc.arg(public_addr)::text::inet AND local_ip=sqlc.arg(local_addr)::text::inet
 AND transport=sqlc.arg(transport) AND first_port=sqlc.arg(first_port) AND last_port=sqlc.arg(last_port) AND peer_first=sqlc.arg(peer_first)
 AND proof=sqlc.arg(proof) AND phase='reserved' AND revision=1 FOR SHARE;

-- name: WithdrawAWGPort :one
UPDATE panel.awg_port_reservations SET phase='withdrawing',revision=revision+1,updated_at=clock_timestamp()
WHERE id=sqlc.arg(id) AND device_id=sqlc.arg(device_id) AND revision=sqlc.arg(expected)::bigint
 AND phase IN ('reserved','applying','active') RETURNING revision;

-- name: ReleaseUnsentAWGPort :one
-- Revision two can only be reached directly from the initial reservation.
UPDATE panel.awg_port_reservations SET phase='released',revision=3,updated_at=clock_timestamp()
WHERE id=sqlc.arg(id) AND device_id=sqlc.arg(device_id) AND phase='withdrawing' AND revision=2 RETURNING revision;

-- name: DispatchAWGPort :one
UPDATE panel.awg_port_reservations AS r
SET phase='applying',revision=2,installation_id=sqlc.arg(installation)::uuid,
    exit_generation=sqlc.arg(generation)::uuid,route_sha256=sqlc.arg(route_digest)::text
WHERE r.id=sqlc.arg(id)::uuid AND r.device_id=sqlc.arg(device)::uuid AND r.exit_node_id=sqlc.arg(node)::uuid
 AND r.proof=sqlc.arg(saved)::jsonb
 AND r.phase='reserved' AND r.revision=1
RETURNING r.revision;

-- name: PinAWGPortIntent :one
INSERT INTO panel.awg_port_anchors(installation_id,intent)
SELECT r.installation_id,sqlc.arg(intent_hash)::bytea
FROM panel.awg_port_reservations r
WHERE r.id=sqlc.arg(id)::uuid AND r.device_id=sqlc.arg(device)::uuid AND r.exit_node_id=sqlc.arg(node)::uuid
 AND r.proof=sqlc.arg(saved)::jsonb
 AND r.installation_id=sqlc.arg(installation)::uuid AND r.exit_generation=sqlc.arg(generation)::uuid
 AND r.route_sha256=sqlc.arg(route_digest)::text
 AND ((NOT sqlc.arg(recovery)::boolean AND r.phase='applying' AND r.revision=2)
      OR (sqlc.arg(recovery)::boolean AND r.phase='withdrawing' AND r.revision=3))
-- Recheck the exact phase after waiting for a concurrent revoke. The
-- shared insert trigger accepts both stages and cannot tell them apart.
FOR UPDATE OF r
RETURNING installation_id;

-- name: FinishAWGPortCleanup :one
INSERT INTO panel.awg_port_cleanup_receipts(installation_id,withdrawal,cleanup_id,intent,record_sha256)
SELECT r.installation_id, r.revision, sqlc.arg(cleanup)::uuid, sqlc.arg(intent_hash)::bytea, sqlc.arg(record_hash)::bytea
FROM panel.awg_port_reservations r
WHERE r.id=sqlc.arg(id)::uuid AND r.device_id=sqlc.arg(device)::uuid AND r.exit_node_id=sqlc.arg(node)::uuid
 AND r.proof=sqlc.arg(saved)::jsonb
 AND r.installation_id=sqlc.arg(installation)::uuid AND r.exit_generation=sqlc.arg(generation)::uuid
 AND r.route_sha256=sqlc.arg(route_digest)::text
 AND r.phase='withdrawing' AND r.revision=sqlc.arg(withdrawal)::bigint
 AND EXISTS(SELECT FROM panel.awg_port_anchors a WHERE a.installation_id=r.installation_id AND a.intent=sqlc.arg(intent_hash))
FOR UPDATE OF r
RETURNING (withdrawal+1)::bigint AS revision;

-- name: ReadAWGPortCleanup :one
SELECT r.revision FROM panel.awg_port_reservations r
WHERE r.id=sqlc.arg(id)::uuid AND r.device_id=sqlc.arg(device)::uuid AND r.exit_node_id=sqlc.arg(node)::uuid
 AND r.proof=sqlc.arg(saved)::jsonb
 AND r.installation_id=sqlc.arg(installation)::uuid AND r.exit_generation=sqlc.arg(generation)::uuid
 AND r.route_sha256=sqlc.arg(route_digest)::text
 AND r.phase='released' AND r.revision=sqlc.arg(withdrawal)::bigint+1
 AND r.cleanup_id=sqlc.arg(cleanup)::uuid AND r.cleanup_intent=sqlc.arg(intent_hash)::bytea;

-- name: LockAWGPortWithdrawal :one
SELECT id FROM panel.awg_port_reservations
WHERE id=sqlc.arg(id)::uuid AND installation_id=sqlc.arg(installation)::uuid
 AND phase IN ('withdrawing','released') FOR UPDATE;

-- name: ListAWGRouterPorts :many
-- Include every active reservation. A missing pin or activation record
-- invalidates the entire owner response instead of silently omitting it.
SELECT r.id, r.proof, r.installation_id::uuid AS installation, r.exit_generation::uuid AS generation,
       r.route_sha256::text AS route_digest, p.leaf_sha256, a.intent, r.activation_sha256,
       (r.activation_nonce IS NOT NULL AND r.revision=3)::boolean AS confirmed
FROM panel.awg_port_reservations r
LEFT JOIN panel.awg_port_exit_pins p ON p.node_id=r.exit_node_id AND p.generation=r.exit_generation
LEFT JOIN panel.awg_port_anchors a ON a.installation_id=r.installation_id
WHERE r.device_id=sqlc.arg(device)::uuid AND r.phase='active'
ORDER BY r.transport COLLATE "C", r.first_port, r.id
FOR SHARE OF r NOWAIT;

-- name: ReadAWGPortLookup :one
-- ARM holds the reservation FOR UPDATE during its RPC. An authenticated
-- reverse lookup must read the committed version without waiting on ARM.
SELECT r.proof,r.device_id,r.installation_id::uuid AS installation,
 r.route_sha256::text AS route_digest,l.expires_at,
 r.transport,r.first_port,r.last_port,r.peer_first,
 host(r.local_ip)::text AS local_addr,host(r.public_ip)::text AS public_addr,r.lease_id
FROM panel.awg_port_reservations r
JOIN panel.awg_port_exit_pins p ON p.node_id=r.exit_node_id AND p.generation=r.exit_generation
JOIN panel.exit_leases l ON l.id=r.lease_id AND l.state='active' AND l.expires_at>clock_timestamp()
WHERE r.id=sqlc.arg(id)::uuid AND r.exit_node_id=sqlc.arg(node)::uuid
 AND r.exit_generation=sqlc.arg(generation)::uuid AND p.leaf_sha256=sqlc.arg(leaf)::bytea
 AND r.phase='applying' AND r.revision=2 AND r.installation_id IS NOT NULL;

-- name: LockAWGPortDispatch :one
SELECT p.leaf_sha256,a.intent
FROM panel.awg_port_reservations r
JOIN panel.awg_port_exit_pins p ON p.node_id=r.exit_node_id AND p.generation=r.exit_generation
LEFT JOIN panel.awg_port_anchors a ON a.installation_id=r.installation_id
WHERE r.id=sqlc.arg(id)::uuid AND r.device_id=sqlc.arg(device)::uuid AND r.exit_node_id=sqlc.arg(node)::uuid
 AND r.proof=sqlc.arg(saved)::jsonb
 AND r.installation_id=sqlc.arg(installation)::uuid AND r.exit_generation=sqlc.arg(generation)::uuid
 AND r.route_sha256=sqlc.arg(route_digest)::text AND r.phase='applying' AND r.revision=2
FOR UPDATE OF r NOWAIT;

-- name: ReadAWGPortApplication :one
SELECT r.proof,r.installation_id::uuid AS installation,r.exit_generation::uuid AS generation,
       r.route_sha256::text AS route_digest,p.leaf_sha256,a.intent
FROM panel.awg_port_reservations r
JOIN panel.awg_port_exit_pins p ON p.node_id=r.exit_node_id AND p.generation=r.exit_generation
JOIN panel.awg_port_anchors a ON a.installation_id=r.installation_id
WHERE r.id=sqlc.arg(id)::uuid AND r.device_id=sqlc.arg(device)::uuid
 AND r.phase='applying' AND r.revision=2;

-- name: ConfirmAWGPortActivation :one
UPDATE panel.awg_port_reservations AS r
SET phase='active',revision=3,activation_nonce=sqlc.arg(nonce)::uuid,
    activation_sha256=sqlc.arg(transcript)::bytea
FROM panel.awg_port_anchors a, panel.awg_port_exit_pins p
WHERE r.id=sqlc.arg(id)::uuid AND r.device_id=sqlc.arg(device)::uuid AND r.exit_node_id=sqlc.arg(node)::uuid
 AND r.phase='applying' AND r.revision=2 AND r.proof=sqlc.arg(saved)::jsonb
 AND r.installation_id=sqlc.arg(installation)::uuid AND r.exit_generation=sqlc.arg(generation)::uuid
 AND r.route_sha256=sqlc.arg(route_digest)::text
 AND a.installation_id=r.installation_id AND a.intent=sqlc.arg(intent_hash)::bytea
 AND p.node_id=r.exit_node_id AND p.generation=r.exit_generation AND p.leaf_sha256=sqlc.arg(leaf_hash)::bytea
RETURNING r.revision;

-- name: WithdrawAbandonedAWGPorts :execrows
-- The reservation trigger timestamps the transition to applying. Allow
-- more than the install worker budget, then enqueue withdrawal only.
WITH abandoned AS (
 SELECT r.id FROM panel.awg_port_reservations r
 WHERE r.phase='applying' AND r.revision=2 AND r.installation_id IS NOT NULL
   AND r.updated_at <= statement_timestamp() - interval '12 seconds'
 ORDER BY r.updated_at, r.id
 LIMIT 16 FOR UPDATE OF r SKIP LOCKED
)
UPDATE panel.awg_port_reservations r SET phase='withdrawing', revision=3
FROM abandoned a WHERE r.id=a.id AND r.phase='applying' AND r.revision=2;

-- name: ClaimAWGPortCleanup :one
-- Commit the retry time before contacting the exit. No row lock may
-- span a network operation, including a failed handshake.
WITH due AS (
    SELECT q.reservation_id FROM panel.awg_port_cleanup_queue q
    WHERE q.next_attempt_at <= statement_timestamp()
    ORDER BY q.next_attempt_at, q.reservation_id
    LIMIT 1 FOR UPDATE OF q SKIP LOCKED
)
UPDATE panel.awg_port_cleanup_queue q
SET next_attempt_at = clock_timestamp() + interval '5 seconds'
FROM due, panel.awg_port_reservations r
WHERE q.reservation_id=due.reservation_id AND r.id=q.reservation_id
  AND r.phase='withdrawing' AND r.revision IN (3,4) AND r.installation_id IS NOT NULL
RETURNING q.reservation_id, r.device_id, r.revision;

-- name: ReadAWGPortWithdrawal :one
-- Recovery is keyed by the operator's exact request, never a fresh grant.
SELECT r.proof, r.installation_id::uuid AS installation, r.exit_generation::uuid AS generation,
       (r.phase='released')::boolean AS completed, p.leaf_sha256, r.route_sha256::text AS route_digest, coalesce(a.intent, ''::bytea)::bytea AS intent_hash
FROM panel.awg_port_reservations r
JOIN panel.awg_port_exit_pins p ON p.node_id=r.exit_node_id AND p.generation=r.exit_generation
LEFT JOIN panel.awg_port_anchors a ON a.installation_id=r.installation_id
WHERE r.id=sqlc.arg(id)::uuid AND r.device_id=sqlc.arg(device)::uuid
 AND ((r.phase='withdrawing' AND r.revision=sqlc.arg(withdrawal)::bigint)
 OR (r.phase='released' AND r.revision=sqlc.arg(withdrawal)::bigint+1 AND EXISTS (
     SELECT FROM panel.awg_port_cleanup_receipts c WHERE c.installation_id=r.installation_id
     AND c.withdrawal=sqlc.arg(withdrawal)::bigint AND c.cleanup_id=r.cleanup_id
     AND c.intent=r.cleanup_intent AND c.intent=a.intent)))
 AND r.installation_id IS NOT NULL AND r.exit_generation IS NOT NULL AND r.route_sha256 IS NOT NULL;

-- name: LockAWGPortArm :one
-- Both keys are held only by the final ARM transaction. They disappear
-- on commit, rollback or loss of the issuing PostgreSQL connection.
SELECT pg_try_advisory_xact_lock(sqlc.arg(lock_key)::bigint)::boolean;

-- name: ReadAWGPortArmIntent :one
SELECT coalesce(a.intent, ''::bytea)::bytea AS intent
FROM panel.awg_port_reservations r
LEFT JOIN panel.awg_port_anchors a ON a.installation_id=r.installation_id
WHERE r.id=sqlc.arg(reservation)::uuid AND r.installation_id=sqlc.arg(installation)::uuid
 AND r.phase='applying' AND r.revision=2 AND NOT pg_catalog.pg_is_in_recovery();

-- name: HasAWGPortArm :one
-- One snapshot of the lock manager, restricted to this database. Both
-- halves must belong to one backend and one virtual transaction. Bigint
-- advisory locks use objsubid=1 and two unsigned 32-bit OID fields.
SELECT EXISTS (
 SELECT 1 FROM pg_catalog.pg_locks l
 WHERE l.locktype='advisory' AND l.granted AND l.mode='ExclusiveLock'
 AND l.database=(SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database())
 AND l.pid IS NOT NULL AND l.pid<>pg_backend_pid() AND l.objsubid=1
 AND ((l.classid=((sqlc.arg(first_key)::bigint >> 32) & 4294967295)::oid
       AND l.objid=(sqlc.arg(first_key)::bigint & 4294967295)::oid)
   OR (l.classid=((sqlc.arg(second_key)::bigint >> 32) & 4294967295)::oid
       AND l.objid=(sqlc.arg(second_key)::bigint & 4294967295)::oid))
 GROUP BY l.pid,l.virtualtransaction
 HAVING count(DISTINCT (l.classid,l.objid))=2
) AS held;
