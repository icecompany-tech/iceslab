-- name: Cascades :many
SELECT id, name, enabled, mode, hide_hops_from_sub, auto_profile, entry_policy_id, next_direction_tag, created_at, updated_at
FROM cascades
ORDER BY created_at, id;

-- name: CascadeByID :one
SELECT id, name, enabled, mode, hide_hops_from_sub, auto_profile, entry_policy_id, next_direction_tag, created_at, updated_at
FROM cascades
WHERE id = $1;

-- name: Hops :many
SELECT id, cascade_id, node_id, position, entry_protocol, link_protocol
FROM cascade_hops
WHERE cascade_id = ANY(@cascade_ids::uuid[])
ORDER BY cascade_id, position, id;

-- name: Positions :many
SELECT p.id, p.cascade_id, p.position, p.entry_protocol, p.link_protocol, p.link_params,
       ARRAY(SELECT n.node_id FROM cascade_position_nodes n WHERE n.position_id = p.id ORDER BY n.node_id)::uuid[] AS node_ids
FROM cascade_positions p
WHERE p.cascade_id = ANY(@cascade_ids::uuid[])
ORDER BY p.cascade_id, p.position, p.id;

-- name: Directions :many
SELECT d.id, d.cascade_id, d.tag, d.country_code, d.link_protocol, d.link_params, d.link_port, d.outbound_id,
       ARRAY(SELECT n.node_id FROM cascade_direction_nodes n WHERE n.direction_id = d.id ORDER BY n.node_id)::uuid[] AS node_ids
FROM cascade_directions d
WHERE d.cascade_id = ANY(@cascade_ids::uuid[])
ORDER BY d.cascade_id, d.tag, d.id;

-- name: Tunnels :many
SELECT cascade_id, from_node_id, to_node_id, index, port
FROM cascade_tunnels
WHERE cascade_id = ANY(@cascade_ids::uuid[])
ORDER BY cascade_id, index;

-- name: Links :many
SELECT cascade_id, from_node_id, to_node_id, direction_tag
FROM cascade_links
WHERE cascade_id = ANY(@cascade_ids::uuid[])
ORDER BY cascade_id, direction_tag, from_node_id, to_node_id;

-- name: MaterialHops :many
SELECT c.mode, h.node_id, h.position, h.link_config FROM cascade_hops h
JOIN cascades c ON c.id = h.cascade_id WHERE h.cascade_id = @cascade_id ORDER BY h.position;

-- name: MaterialLinks :many
SELECT from_node_id, to_node_id, direction_tag, config FROM cascade_links
WHERE cascade_id = @cascade_id ORDER BY direction_tag, from_node_id, to_node_id;

-- name: MaterialTunnels :many
SELECT id, from_node_id, to_node_id, "index", port, config FROM cascade_tunnels
WHERE cascade_id = @cascade_id ORDER BY "index";

-- name: LockTunnelIndexes :exec
SELECT pg_advisory_xact_lock(hashtext('cascade-tunnel-index'));

-- name: UsedTunnelIndexes :many
SELECT "index" FROM cascade_tunnels
WHERE NOT (id=ANY(COALESCE(@dropped_ids::uuid[], '{}'::uuid[]))) ORDER BY "index";

-- name: InsertCascade :exec
INSERT INTO cascades (id, name, enabled, mode, hide_hops_from_sub, auto_profile, entry_policy_id, next_direction_tag, updated_at)
VALUES (@id, @name, @enabled, @mode, @hide_hops_from_sub, @auto_profile, @entry_policy_id, @next_direction_tag, CURRENT_TIMESTAMP);

-- name: InsertHop :exec
INSERT INTO cascade_hops (id, cascade_id, node_id, position, entry_protocol, link_protocol)
VALUES (@id, @cascade_id, @node_id, @position, @entry_protocol, @link_protocol);

-- name: InsertPosition :exec
INSERT INTO cascade_positions (id, cascade_id, position, entry_protocol, link_protocol, link_params)
VALUES (@id, @cascade_id, @position, @entry_protocol, @link_protocol, @link_params);

-- name: AttachPositionNode :exec
INSERT INTO cascade_position_nodes (position_id, node_id) VALUES (@position_id, @node_id);

-- name: InsertDirection :exec
INSERT INTO cascade_directions (id, cascade_id, tag, country_code, outbound_id, link_protocol, link_params, link_port)
VALUES (@id, @cascade_id, @tag, @country_code, @outbound_id, @link_protocol, @link_params, @link_port);

-- name: AttachDirectionNode :exec
INSERT INTO cascade_direction_nodes (direction_id, node_id) VALUES (@direction_id, @node_id);

-- name: SetHopMaterial :execrows
UPDATE cascade_hops SET link_config = @link_config
WHERE cascade_id = @cascade_id AND position = @position AND node_id = @node_id;

-- name: DropTunnelMaterials :execrows
DELETE FROM cascade_tunnels WHERE cascade_id = @cascade_id AND id = ANY(@dropped_ids::uuid[]);

-- name: InsertLinkMaterial :exec
INSERT INTO cascade_links (id, cascade_id, from_node_id, to_node_id, direction_tag, protocol, config, port)
VALUES (@id, @cascade_id, @from_node_id, @to_node_id, @direction_tag, @protocol, @config, @port);

-- name: InsertTunnelMaterial :exec
INSERT INTO cascade_tunnels (id, cascade_id, from_node_id, to_node_id, "index", port, config)
VALUES (@id, @cascade_id, @from_node_id, @to_node_id, @index, @port, @config);

-- name: LockCascadeNodes :many
SELECT id FROM nodes
WHERE id = ANY(@node_ids::uuid[]) AND deleted_at IS NULL
ORDER BY id FOR NO KEY UPDATE;

-- name: LockCascadeEntryPolicy :one
SELECT id FROM route_policies WHERE id = @policy_id FOR KEY SHARE;

-- name: HasGRENodeRules :one
SELECT EXISTS (
  SELECT 1 FROM nodes n JOIN node_policy_rules r ON r.policy_id = n.policy_id
  WHERE r.enabled AND (n.id = @entry_node_id::uuid OR
    (n.id = @exit_node_id::uuid AND r.action_kind <> 'cascade'))
);

-- name: HasGREUserPolicy :one
-- A policy grant matters only through a squad that can serve this entry and
-- this exit to an active member. Match subscription host narrowing and the
-- full inbound roster's expiry cut-off. For R1 there is one direction.
SELECT EXISTS (
  SELECT 1 FROM group_route_policies grant_policy
  JOIN group_profiles gp ON gp.group_id = grant_policy.group_id
  JOIN profiles p ON p.id = gp.profile_id AND p.enabled
  JOIN profile_node_bindings b ON b.profile_id = p.id AND b.enabled
  JOIN hosts h ON h.binding_id = b.id AND h.enabled
  WHERE b.node_id = @entry_node_id::uuid
    AND (@entry_protocol::text = 'xray' OR p.protocol = @entry_protocol::text)
    AND (NOT EXISTS (SELECT 1 FROM group_hosts gh WHERE gh.group_id = gp.group_id)
         OR EXISTS (SELECT 1 FROM group_hosts gh WHERE gh.group_id = gp.group_id AND gh.host_id = h.id))
    AND NOT EXISTS (
      SELECT 1 FROM group_cascades_off off WHERE off.group_id = gp.group_id AND off.cascade_id = @cascade_id::uuid
    )
    AND (
      NOT EXISTS (SELECT 1 FROM group_cascade_exits ex WHERE ex.group_id = gp.group_id AND ex.cascade_id = @cascade_id::uuid)
      OR EXISTS (SELECT 1 FROM group_cascade_exits ex WHERE ex.group_id = gp.group_id AND ex.cascade_id = @cascade_id::uuid
                 AND (ex.direction_id = @direction_id::uuid OR ex.exit_node_id = @exit_node_id::uuid))
    )
    AND EXISTS (
      SELECT 1 FROM group_members gm JOIN users u ON u.id = gm.user_id
      WHERE gm.group_id = gp.group_id AND u.deleted_at IS NULL AND u.status = 'active'
        AND (u.expire_at IS NULL OR u.expire_at > statement_timestamp())
    )
);

-- name: HasStoredGRE :one
SELECT EXISTS (
  SELECT 1 FROM cascade_positions p WHERE p.cascade_id = @cascade_id::uuid AND p.link_params->>'underlay' = 'gre'
  UNION ALL
  SELECT 1 FROM cascade_directions d WHERE d.cascade_id = @cascade_id::uuid AND d.link_params->>'underlay' = 'gre'
);

-- name: ConflictingCascadeMembership :one
WITH members AS (
  SELECT cascade_id, node_id FROM cascade_hops WHERE node_id = ANY(@node_ids::uuid[])
  UNION
  SELECT p.cascade_id, n.node_id FROM cascade_position_nodes n
  JOIN cascade_positions p ON p.id = n.position_id WHERE n.node_id = ANY(@node_ids::uuid[])
  UNION
  SELECT d.cascade_id, n.node_id FROM cascade_direction_nodes n
  JOIN cascade_directions d ON d.id = n.direction_id WHERE n.node_id = ANY(@node_ids::uuid[])
)
SELECT c.id AS cascade_id, c.name AS cascade_name, n.id AS node_id, n.name AS node_name
FROM members m JOIN cascades c ON c.id = m.cascade_id JOIN nodes n ON n.id = m.node_id
WHERE c.enabled AND c.id <> @cascade_id
ORDER BY c.created_at, c.id, array_position(@node_ids::uuid[], n.id)
LIMIT 1;

-- name: CascadeMemberIDs :many
SELECT h.node_id FROM cascade_hops h WHERE h.cascade_id = @cascade_id
UNION
SELECT n.node_id FROM cascade_position_nodes n JOIN cascade_positions p ON p.id = n.position_id
WHERE p.cascade_id = @cascade_id
UNION
SELECT n.node_id FROM cascade_direction_nodes n JOIN cascade_directions d ON d.id = n.direction_id
WHERE d.cascade_id = @cascade_id
ORDER BY node_id;

-- name: CascadeBindingPortClaims :many
SELECT b.node_id, n.name AS node_name, b.port, b.transport, p.name AS profile_name
FROM profile_node_bindings b JOIN nodes n ON n.id = b.node_id JOIN profiles p ON p.id = b.profile_id
WHERE b.node_id = ANY(@node_ids::uuid[]) AND b.port = ANY(@ports::int[])
ORDER BY b.node_id, b.port, b.transport, p.name;

-- name: LockCascade :one
SELECT id FROM cascades WHERE id = @id FOR UPDATE;

-- name: CascadePolicyReferences :many
SELECT DISTINCT p.name
FROM node_policy_rules r
JOIN node_policies p ON p.id = r.policy_id
JOIN cascade_directions d ON d.id = r.action_direction_id
WHERE d.cascade_id = @cascade_id
ORDER BY p.name;

-- name: CascadeDeleteMemberIDs :many
SELECT h.node_id FROM cascade_hops h WHERE h.cascade_id = @cascade_id
UNION SELECT n.node_id FROM cascade_positions p JOIN cascade_position_nodes n ON n.position_id = p.id WHERE p.cascade_id = @cascade_id
UNION SELECT n.node_id FROM cascade_directions d JOIN cascade_direction_nodes n ON n.direction_id = d.id WHERE d.cascade_id = @cascade_id
UNION SELECT t.from_node_id FROM cascade_tunnels t WHERE t.cascade_id = @cascade_id
UNION SELECT t.to_node_id FROM cascade_tunnels t WHERE t.cascade_id = @cascade_id;

-- name: DeleteCascade :one
DELETE FROM cascades WHERE id = @id RETURNING id;

-- name: CascadeTunnelsForRotate :many
SELECT id, from_node_id, to_node_id FROM cascade_tunnels WHERE cascade_id = @cascade_id;

-- name: CascadeTunnelsForRotatePair :many
SELECT id, from_node_id, to_node_id FROM cascade_tunnels
WHERE cascade_id = @cascade_id AND from_node_id = @from_node_id AND to_node_id = @to_node_id;

-- name: UpdateTunnelConfig :exec
UPDATE cascade_tunnels SET config = @config WHERE id = @id AND cascade_id = @cascade_id;

-- name: UpdateCascadeFields :exec
UPDATE cascades
SET name = CASE WHEN @name_set::boolean THEN @name::text ELSE name END,
    enabled = CASE WHEN @enabled_set::boolean THEN @enabled::boolean ELSE enabled END,
    mode = CASE WHEN @mode_set::boolean THEN @mode::text ELSE mode END,
    hide_hops_from_sub = CASE WHEN @hide_hops_from_sub_set::boolean THEN @hide_hops_from_sub::boolean ELSE hide_hops_from_sub END,
    auto_profile = CASE WHEN @auto_profile_set::boolean THEN @auto_profile::boolean ELSE auto_profile END,
    entry_policy_id = CASE WHEN @entry_policy_set::boolean THEN sqlc.narg(entry_policy_id)::uuid ELSE entry_policy_id END,
    next_direction_tag = CASE WHEN @next_direction_tag_set::boolean THEN @next_direction_tag::int ELSE next_direction_tag END,
    updated_at = CURRENT_TIMESTAMP
WHERE id = @id;

-- name: DeleteCascadeLinks :exec
DELETE FROM cascade_links WHERE cascade_id = @cascade_id;

-- name: DeleteCascadeTunnels :exec
DELETE FROM cascade_tunnels WHERE cascade_id = @cascade_id;

-- name: DeleteCascadeHops :exec
DELETE FROM cascade_hops WHERE cascade_id = @cascade_id;

-- name: DeleteCascadePositionNodes :exec
DELETE FROM cascade_position_nodes WHERE position_id IN (SELECT id FROM cascade_positions WHERE cascade_id = @cascade_id);

-- name: DeleteCascadePositions :exec
DELETE FROM cascade_positions WHERE cascade_id = @cascade_id;

-- name: DeleteCascadeDirectionNodes :exec
DELETE FROM cascade_direction_nodes WHERE direction_id IN (SELECT id FROM cascade_directions WHERE cascade_id = @cascade_id);

-- name: DeleteCascadeDirectionsExcept :exec
DELETE FROM cascade_directions WHERE cascade_id = @cascade_id AND NOT (id = ANY(@keep_ids::uuid[]));

-- name: UpsertCascadeDirection :exec
INSERT INTO cascade_directions(id,cascade_id,tag,country_code,outbound_id,link_protocol,link_params)
VALUES (@id,@cascade_id,@tag,@country_code,@outbound_id,@link_protocol,@link_params)
ON CONFLICT(id) DO UPDATE SET tag=EXCLUDED.tag,country_code=EXCLUDED.country_code,
  outbound_id=EXCLUDED.outbound_id,link_protocol=EXCLUDED.link_protocol,link_params=EXCLUDED.link_params;

-- name: LockGRESlots :exec
SELECT pg_advisory_xact_lock(hashtext('panel.gre_links.slot'));

-- name: GREPairs :many
SELECT * FROM panel.gre_links
WHERE cascade_id = @cascade_id ORDER BY slot;

-- name: NextGRESlot :one
SELECT (COALESCE(MAX(slot), 0) + 1)::integer FROM panel.gre_links;

-- name: ReserveGREPair :one
INSERT INTO panel.gre_links (cascade_id, from_node_id, to_node_id, link_id, slot, from_outer, to_outer, mtu)
VALUES (@cascade_id, @from_node_id, @to_node_id, @link_id, @slot, @from_outer, @to_outer, @mtu)
RETURNING *;

-- name: ReviseGREPair :one
UPDATE panel.gre_links
SET from_outer = @from_outer, to_outer = @to_outer, mtu = @mtu,
    revision = revision + 1, withdrawn = false
WHERE link_id = @link_id AND revision = @expected_revision
RETURNING *;

-- name: WithdrawGREPair :execrows
UPDATE panel.gre_links SET revision = revision + 1, withdrawn = true
WHERE link_id = @link_id AND revision = @expected_revision AND NOT withdrawn;

-- name: AdvanceGREWithdrawal :one
UPDATE panel.gre_links SET revision = GREATEST(revision, @revision_floor::bigint) + 1, withdrawn = true
WHERE link_id = @link_id AND revision = @expected_revision
RETURNING revision;

-- name: PromoteGREHandover :execrows
UPDATE panel.gre_links SET revision = @next_revision
WHERE link_id = @link_id AND revision = @expected_revision AND NOT withdrawn AND @next_revision > revision;

-- name: WithdrawCascadeGRE :exec
UPDATE panel.gre_links SET revision = revision + 1, withdrawn = true
WHERE cascade_id = @cascade_id AND NOT withdrawn;

-- name: LockGREAllocation :one
SELECT * FROM panel.gre_links WHERE link_id = @link_id FOR UPDATE;

-- name: ReadGREAttempt :one
SELECT state FROM panel.gre_attempts WHERE link_id = @link_id;

-- name: SaveGREAttempt :exec
INSERT INTO panel.gre_attempts (link_id, state) VALUES (@link_id, @state::jsonb)
ON CONFLICT (link_id) DO UPDATE SET state = EXCLUDED.state;

-- name: PendingGREAttempts :many
SELECT l.link_id
FROM panel.gre_links l
LEFT JOIN panel.gre_attempts a ON a.link_id = l.link_id
WHERE (a.state IS NOT NULL AND a.state ->> 'Phase' <> 'removed')
   OR (NOT l.withdrawn AND
       (a.state IS NULL OR l.revision > (a.state ->> 'Revision')::bigint))
ORDER BY l.link_id;

-- name: FindGREAllocation :one
SELECT * FROM panel.gre_links WHERE link_id = @link_id;
