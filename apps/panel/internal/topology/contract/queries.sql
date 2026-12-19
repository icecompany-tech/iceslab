-- name: OutboundUses :many
SELECT d.outbound_id::uuid AS outbound_id, c.id AS cascade_id, c.name AS cascade_name, d.tag
FROM cascade_directions d
JOIN cascades c ON c.id = d.cascade_id
WHERE d.outbound_id IS NOT NULL
ORDER BY d.outbound_id, c.id, d.tag;

-- name: DirectionPools :many
SELECT direction_id, node_id
FROM cascade_direction_nodes
WHERE direction_id = ANY(@direction_ids::uuid[])
ORDER BY direction_id, node_id;
-- name: EnabledCascadeMembers :many
SELECT c.id, c.name, c.hide_hops_from_sub, m.node_id, m.position, m.kind
FROM cascades c
JOIN (
    SELECT h.cascade_id, h.node_id, h.position, 'hop'::text AS kind FROM cascade_hops h
    UNION ALL
    SELECT p.cascade_id, n.node_id, p.position, 'position'::text FROM cascade_positions p JOIN cascade_position_nodes n ON n.position_id = p.id
    UNION ALL
    SELECT d.cascade_id, n.node_id, -1, 'direction'::text FROM cascade_directions d JOIN cascade_direction_nodes n ON n.direction_id = d.id
) m ON m.cascade_id = c.id
WHERE c.enabled
ORDER BY c.created_at, c.id;
-- name: NodePolicyNames :many
SELECT id, name
FROM node_policies;

-- name: NodePolicyRuleLists :many
SELECT policy_id, match_domain, match_ip
FROM node_policy_rules;

-- name: NodesOnPolicies :many
SELECT id, policy_id::uuid AS policy_id
FROM nodes
WHERE policy_id IS NOT NULL;

-- name: PoliciesOfNodes :many
SELECT id, policy_id
FROM nodes
WHERE id = ANY(@ids::uuid[]);

-- name: CascadesOfNodes :many
SELECT c.id, c.name, c.enabled
FROM cascades c
WHERE EXISTS (SELECT 1 FROM cascade_hops h WHERE h.cascade_id = c.id AND h.node_id = ANY(@ids::uuid[]))
   OR EXISTS (SELECT 1 FROM cascade_positions p JOIN cascade_position_nodes n ON n.position_id = p.id
              WHERE p.cascade_id = c.id AND n.node_id = ANY(@ids::uuid[]))
   OR EXISTS (SELECT 1 FROM cascade_directions d JOIN cascade_direction_nodes n ON n.direction_id = d.id
              WHERE d.cascade_id = c.id AND n.node_id = ANY(@ids::uuid[]))
   OR EXISTS (SELECT 1 FROM cascade_tunnels t WHERE t.cascade_id = c.id
              AND (t.from_node_id = ANY(@ids::uuid[]) OR t.to_node_id = ANY(@ids::uuid[])));

-- name: CascadeParts :many
SELECT p.cascade_id, 'position'::text AS kind, n.node_id, p.position, p.entry_protocol
FROM cascade_positions p LEFT JOIN cascade_position_nodes n ON n.position_id = p.id
WHERE p.cascade_id = ANY(@cascade_ids::uuid[])
UNION ALL
SELECT h.cascade_id, 'hop'::text, h.node_id, h.position, NULL::text
FROM cascade_hops h WHERE h.cascade_id = ANY(@cascade_ids::uuid[])
UNION ALL
SELECT d.cascade_id, 'direction'::text, n.node_id, 0, NULL::text
FROM cascade_directions d LEFT JOIN cascade_direction_nodes n ON n.direction_id = d.id
WHERE d.cascade_id = ANY(@cascade_ids::uuid[])
UNION ALL
SELECT t.cascade_id, 'tunnel-from'::text, t.from_node_id, 0, NULL::text
FROM cascade_tunnels t WHERE t.cascade_id = ANY(@cascade_ids::uuid[])
UNION ALL
SELECT t.cascade_id, 'tunnel-to'::text, t.to_node_id, 0, NULL::text
FROM cascade_tunnels t WHERE t.cascade_id = ANY(@cascade_ids::uuid[]);

-- name: CascadeSaved :many
SELECT updated_at
FROM cascades
WHERE id = @id;

-- name: CascadeMemberRows :many
SELECT 'position'::text AS kind, p.position AS ord, n.node_id
FROM cascade_positions p JOIN cascade_position_nodes n ON n.position_id = p.id
WHERE p.cascade_id = @cascade_id
UNION ALL
SELECT 'direction'::text, d.tag, n.node_id
FROM cascade_directions d JOIN cascade_direction_nodes n ON n.direction_id = d.id
WHERE d.cascade_id = @cascade_id
UNION ALL
SELECT 'hop'::text, h.position, h.node_id
FROM cascade_hops h
WHERE h.cascade_id = @cascade_id;

-- name: CascadePositionCount :one
SELECT count(*)::int
FROM cascade_positions
WHERE cascade_id = @cascade_id;

-- name: ChainOwner :many
SELECT c.id
FROM cascades c
WHERE c.enabled AND NOT (c.id = ANY(@dead::uuid[]))
  AND (EXISTS (SELECT 1 FROM cascade_links l WHERE l.cascade_id = c.id AND (l.from_node_id = @node_id OR l.to_node_id = @node_id))
       OR (EXISTS (SELECT 1 FROM cascade_positions p JOIN cascade_position_nodes n ON n.position_id = p.id
                   WHERE p.cascade_id = c.id AND n.node_id = @node_id)
           AND EXISTS (SELECT 1 FROM cascade_directions d WHERE d.cascade_id = c.id AND d.outbound_id IS NOT NULL)))
ORDER BY c.created_at, c.id
LIMIT 1;

-- name: ChainCascade :one
SELECT auto_profile, entry_policy_id
FROM cascades
WHERE id = @id;

-- name: ChainPositions :many
SELECT p.position, p.entry_protocol, p.link_params,
       COALESCE(array_agg(n.node_id ORDER BY n.node_id) FILTER (WHERE n.node_id IS NOT NULL), '{}')::uuid[] AS node_ids
FROM cascade_positions p
LEFT JOIN cascade_position_nodes n ON n.position_id = p.id
WHERE p.cascade_id = @cascade_id
GROUP BY p.id
ORDER BY p.position;

-- name: ChainDirections :many
SELECT d.id, d.tag, d.link_params, d.outbound_id,
       COALESCE(array_agg(n.node_id ORDER BY n.node_id) FILTER (WHERE n.node_id IS NOT NULL), '{}')::uuid[] AS node_ids
FROM cascade_directions d
LEFT JOIN cascade_direction_nodes n ON n.direction_id = d.id
WHERE d.cascade_id = @cascade_id
GROUP BY d.id
ORDER BY d.tag;

-- name: ChainLinks :many
SELECT from_node_id, to_node_id, direction_tag, config
FROM cascade_links
WHERE cascade_id = @cascade_id
ORDER BY direction_tag, from_node_id, to_node_id, id;

-- name: ChainTunnels :many
SELECT from_node_id, to_node_id, index, port, config
FROM cascade_tunnels
WHERE cascade_id = @cascade_id
ORDER BY index;

-- name: EnabledPolicyRules :many
SELECT r.id, r.match_domain, r.match_ip, r.match_port, r.match_protocol, r.match_network, r.action_kind,
       d.tag AS direction_tag, d.cascade_id AS direction_cascade_id
FROM node_policy_rules r
LEFT JOIN cascade_directions d ON d.id = r.action_direction_id
WHERE r.policy_id = @policy_id AND r.enabled
ORDER BY r.position;

-- name: HopCascadeOf :many
SELECT c.id, c.mode
FROM cascades c
WHERE c.enabled AND NOT (c.id = ANY(@dead::uuid[]))
  AND EXISTS (SELECT 1 FROM cascade_hops h WHERE h.cascade_id = c.id AND h.node_id = @node_id)
ORDER BY c.created_at, c.id
LIMIT 1;

-- name: HopsOf :many
SELECT node_id, position, entry_protocol, link_config
FROM cascade_hops
WHERE cascade_id = @cascade_id
ORDER BY position;

-- name: LegsFrom :one
SELECT count(*)::int
FROM cascade_links
WHERE cascade_id = @cascade_id AND from_node_id = @node_id AND direction_tag = @direction_tag;

-- name: GateCascade :many
SELECT c.enabled, c.auto_profile,
       (SELECT p.entry_protocol FROM cascade_positions p WHERE p.cascade_id = c.id AND p.position = 0) AS entry_protocol,
       COALESCE((SELECT array_agg(n.node_id ORDER BY n.node_id) FROM cascade_positions p
                 JOIN cascade_position_nodes n ON n.position_id = p.id
                 WHERE p.cascade_id = c.id AND p.position = 0), '{}')::uuid[] AS entry_node_ids
FROM cascades c
WHERE c.id = @id;

-- name: GateDirections :many
SELECT d.id, d.tag, (d.outbound_id IS NOT NULL OR EXISTS (SELECT 1 FROM cascade_direction_nodes n WHERE n.direction_id = d.id))::bool AS serves
FROM cascade_directions d
WHERE d.cascade_id = @cascade_id
ORDER BY d.tag;

-- name: MembershipCascadeEntries :many
SELECT DISTINCT n.node_id
FROM cascade_position_nodes n
JOIN cascade_positions p ON p.id=n.position_id
JOIN cascades c ON c.id=p.cascade_id
WHERE p.position=0 AND c.enabled AND n.node_id=ANY(@node_ids::uuid[]);

-- name: ChainOnlyEntries :many
SELECT c.id, p.entry_protocol::text AS entry_protocol,
       COALESCE(array_agg(n.node_id ORDER BY n.node_id) FILTER (WHERE n.node_id IS NOT NULL), '{}')::uuid[] AS node_ids
FROM cascades c
JOIN cascade_positions p ON p.cascade_id = c.id AND p.position = 0
LEFT JOIN cascade_position_nodes n ON n.position_id = p.id
WHERE c.enabled AND NOT (c.id = ANY(@dead::uuid[])) AND p.entry_protocol IN ('hysteria', 'amneziawg')
GROUP BY c.id, p.entry_protocol
ORDER BY c.id;

-- name: CascadeRulesOfPolicy :many
SELECT r.id, d.tag AS direction_tag
FROM node_policy_rules r
LEFT JOIN cascade_directions d ON d.id = r.action_direction_id
WHERE r.policy_id = @policy_id AND r.action_kind = 'cascade'
ORDER BY r.position, r.id;

-- name: SquadExitTopology :many
SELECT c.id AS cascade_id,c.name,p.entry_protocol,d.id AS direction_id,n.node_id
FROM cascades c
LEFT JOIN cascade_positions p ON p.cascade_id=c.id AND p.position=0
LEFT JOIN cascade_directions d ON d.cascade_id=c.id
LEFT JOIN cascade_direction_nodes n ON n.direction_id=d.id
WHERE c.id=ANY(@ids::uuid[]) ORDER BY c.id,d.id,n.node_id;

-- name: LivePolicyEntries :many
SELECT h.node_id FROM cascade_hops h JOIN cascades c ON c.id=h.cascade_id
WHERE c.enabled AND h.position=0
UNION SELECT n.node_id FROM cascade_position_nodes n JOIN cascade_positions p ON p.id=n.position_id
JOIN cascades c ON c.id=p.cascade_id WHERE c.enabled AND p.position=0 ORDER BY node_id;

-- name: EntryPolicyHolders :many
SELECT id,name FROM cascades WHERE entry_policy_id = @id::uuid ORDER BY name;

-- name: NamedOutboundDirections :many
SELECT c.id AS cascade_id,c.name AS cascade_name,d.tag FROM cascade_directions d
JOIN cascades c ON c.id=d.cascade_id WHERE d.outbound_id = @id::uuid ORDER BY d.cascade_id,d.tag;

-- name: NamedOutboundRedrawNodes :many
SELECT DISTINCT n.node_id FROM cascade_directions d JOIN cascade_positions p ON p.cascade_id=d.cascade_id
JOIN cascade_position_nodes n ON n.position_id=p.id WHERE d.outbound_id = @id::uuid ORDER BY n.node_id;

-- name: ReceivingPortCascades :many
-- Include older cascades whose link was stored only on a hop. The previous
-- hop carries the listener for a chain, while an exit can carry its own link.
WITH ordered_hops AS (
 SELECT h.node_id,h.cascade_id,h.link_config,
        lag(h.link_config) OVER (PARTITION BY h.cascade_id ORDER BY h.position) AS previous,
        row_number() OVER (PARTITION BY h.cascade_id ORDER BY h.position) AS ord
 FROM cascade_hops h
 WHERE @port::int >= 24000 AND EXISTS (SELECT 1 FROM cascade_hops candidate
   WHERE candidate.cascade_id=h.cascade_id AND candidate.node_id= @node_id::uuid)
), cells AS (
 SELECT l.cascade_id, l.config->>'protocol' AS cell, 1 AS source_order FROM cascade_links l
 WHERE l.to_node_id= @node_id AND l.port= @port
 UNION ALL
 SELECT t.cascade_id,'hy2'::text AS cell, 2 AS source_order FROM cascade_tunnels t
 WHERE t.to_node_id= @node_id AND t.port= @port
 UNION ALL
 SELECT h.cascade_id,h.previous->>'protocol' AS cell, 3 AS source_order FROM ordered_hops h
 WHERE h.node_id= @node_id AND h.previous->'port'=to_jsonb(@port::int)
 UNION ALL
 SELECT h.cascade_id,h.link_config->>'protocol' AS cell, 3 AS source_order FROM ordered_hops h
 WHERE h.node_id= @node_id AND h.ord>1 AND h.link_config->'port'=to_jsonb(@port::int)
)
SELECT c.name FROM cells x JOIN cascades c ON c.id=x.cascade_id
WHERE CASE WHEN x.cell='shadowsocks' THEN @transport::text IN ('tcp','udp')
           WHEN x.cell IN ('hy2','tuic') THEN @transport::text='udp'
           ELSE @transport::text='tcp' END
GROUP BY c.name ORDER BY min(x.source_order), c.name;

-- name: ExposurePortCascades :many
-- Same role/transport resolution as ReceivingPortCascades, but only enabled
-- cascades are expected listeners for the node exposure advisory.
WITH ordered_hops AS (
 SELECT h.node_id,h.cascade_id,h.link_config,
        lag(h.link_config) OVER (PARTITION BY h.cascade_id ORDER BY h.position) AS previous,
        row_number() OVER (PARTITION BY h.cascade_id ORDER BY h.position) AS ord
 FROM cascade_hops h
 WHERE @port::int >= 24000 AND EXISTS (SELECT 1 FROM cascade_hops candidate
   WHERE candidate.cascade_id=h.cascade_id AND candidate.node_id= @node_id::uuid)
), cells AS (
 SELECT l.cascade_id, l.config->>'protocol' AS cell, 1 AS source_order FROM cascade_links l
 WHERE l.to_node_id= @node_id AND l.port= @port
 UNION ALL
 SELECT t.cascade_id,'hy2'::text AS cell, 2 AS source_order FROM cascade_tunnels t
 WHERE t.to_node_id= @node_id AND t.port= @port
 UNION ALL
 SELECT h.cascade_id,h.previous->>'protocol' AS cell, 3 AS source_order FROM ordered_hops h
 WHERE h.node_id= @node_id AND h.previous->'port'=to_jsonb(@port::int)
 UNION ALL
 SELECT h.cascade_id,h.link_config->>'protocol' AS cell, 3 AS source_order FROM ordered_hops h
 WHERE h.node_id= @node_id AND h.ord>1 AND h.link_config->'port'=to_jsonb(@port::int)
)
SELECT c.name FROM cells x JOIN cascades c ON c.id=x.cascade_id AND c.enabled
WHERE CASE WHEN x.cell='shadowsocks' THEN @transport::text IN ('tcp','udp')
           WHEN x.cell IN ('hy2','tuic') THEN @transport::text='udp'
           ELSE @transport::text='tcp' END
GROUP BY c.name ORDER BY min(x.source_order), c.name;

-- name: CascadesUsingNode :many
SELECT c.name FROM cascades c WHERE c.id IN (
 SELECT h.cascade_id FROM cascade_hops h WHERE h.node_id = @node_id
 UNION ALL
 SELECT p.cascade_id FROM cascade_positions p JOIN cascade_position_nodes n ON n.position_id = p.id WHERE n.node_id = @node_id
 UNION ALL
 SELECT d.cascade_id FROM cascade_directions d JOIN cascade_direction_nodes n ON n.direction_id = d.id WHERE n.node_id = @node_id
) ORDER BY c.name, c.id;

-- name: HasNodePolicy :one
SELECT EXISTS(SELECT 1 FROM node_policies WHERE id = @id);

-- name: AssignNodePolicy :exec
UPDATE nodes SET policy_id = sqlc.narg(policy_id)::uuid WHERE id = @id AND deleted_at IS NULL;
