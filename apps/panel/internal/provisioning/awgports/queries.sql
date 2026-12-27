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
