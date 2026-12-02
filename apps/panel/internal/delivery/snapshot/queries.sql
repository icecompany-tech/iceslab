-- name: DirectCandidates :many
-- A node claimed by an older enabled cascade makes the whole newer cascade
-- inactive. Even an inactive claimant reserves nodes against later claimants,
-- as in cascade-exclusive.ts. Resolve exposure before subscriber pool ranking.
WITH membership AS (
    SELECT cascade_id, node_id, position, 'hop'::text AS shape, entry_protocol FROM cascade_hops
    UNION ALL
    SELECT p.cascade_id, pn.node_id, p.position, 'position', p.entry_protocol
      FROM cascade_position_nodes pn JOIN cascade_positions p ON p.id = pn.position_id
    UNION ALL
    SELECT d.cascade_id, dn.node_id, -1, 'direction', NULL
      FROM cascade_direction_nodes dn JOIN cascade_directions d ON d.id = dn.direction_id
), claims AS (
    SELECT m.*, c.hide_hops_from_sub,
           first_value(c.id) OVER (PARTITION BY m.node_id ORDER BY c.created_at, c.id) AS owner
      FROM membership m JOIN cascades c ON c.id = m.cascade_id WHERE c.enabled
), live AS (
    SELECT cl.* FROM claims cl
     WHERE NOT EXISTS (SELECT 1 FROM claims lost WHERE lost.cascade_id = cl.cascade_id AND lost.owner <> lost.cascade_id)
), hidden_nodes AS (
    SELECT node_id FROM live WHERE hide_hops_from_sub
     GROUP BY node_id HAVING NOT bool_or(position = 0)
), entries AS (
    SELECT DISTINCT l.node_id, l.cascade_id FROM live l
     WHERE l.position = 0 AND (CASE WHEN EXISTS (SELECT 1 FROM cascade_directions d WHERE d.cascade_id = l.cascade_id)
       THEN l.shape = 'position' AND COALESCE(l.entry_protocol, '') NOT IN ('hysteria','amneziawg')
       ELSE l.shape = 'hop' END)
), chain_gates AS (
    SELECT DISTINCT l.node_id, l.cascade_id, l.entry_protocol FROM live l
     WHERE l.position = 0 AND l.shape = 'position' AND l.entry_protocol IN ('hysteria','amneziawg')
)
SELECT h.id, b.id AS binding_id, b.profile_id, n.id AS node_id,
       COALESCE(n.max_users, 500)::integer AS weight, p.protocol, COALESCE(entry.cascade_id::text, '')::text AS entry_cascade_id,
       COALESCE(gate.cascade_id::text, '')::text AS chain_gate_id,
       (n.status = 'unreachable')::boolean AS unreachable, n.last_status_change,
       (('raw' = ANY(h.disable_for_formats)) IS TRUE)::boolean AS raw_disabled,
       (('plain' = ANY(h.disable_for_formats)) IS TRUE)::boolean AS plain_disabled,
       (('singbox' = ANY(h.disable_for_formats)) IS TRUE)::boolean AS singbox_disabled,
       (ARRAY['clash','mihomo']::text[] && h.disable_for_formats IS TRUE)::boolean AS mihomo_disabled,
       (('stash' = ANY(h.disable_for_formats)) IS TRUE)::boolean AS stash_disabled,
       (('clash-legacy' = ANY(h.disable_for_formats)) IS TRUE)::boolean AS clash_legacy_disabled,
       (('xrayjson' = ANY(h.disable_for_formats)) IS TRUE)::boolean AS xray_json_disabled,
       (('xrayjson-array' = ANY(h.disable_for_formats)) IS TRUE)::boolean AS xray_json_array_disabled,
       ((p.protocol='xray' AND config_kind.subprotocol='vmess' AND h.allow_insecure) IS TRUE)::boolean AS vmess_allow_insecure,
       (CASE WHEN p.protocol='xray' AND config_kind.subprotocol='vmess'
         AND COALESCE(octet_length(to_jsonb(h.alpn)::text),0) <= 8192
         AND COALESCE(array_ndims(h.alpn),1) <= 1
         AND NOT EXISTS (SELECT 1 FROM unnest(h.alpn) AS item(name) WHERE item.name IS NULL)
         THEN COALESCE(to_jsonb(h.alpn),'[]'::jsonb) END)::jsonb AS vmess_alpn,
       COALESCE(CASE WHEN p.protocol='hysteria' AND hy.native_pair AND octet_length(n.hysteria_tls->>'certPem') <= 65536
         AND position('-----BEGIN CERTIFICATE-----' in n.hysteria_tls->>'certPem') > 0
         AND position('PRIVATE KEY' in n.hysteria_tls->>'certPem') = 0
         THEN n.hysteria_tls->>'certPem' END, '')::text AS public_certificate,
       (CASE WHEN p.protocol='shadowtls' AND NOT EXISTS (
          SELECT 1 FROM unnest(ARRAY['handshake','ssMethod','ssPassword']) AS key(name)
          WHERE COALESCE(jsonb_typeof(cfg.settings->key.name), 'null') NOT IN ('null','string')
            OR octet_length(cfg.settings->>key.name) > 1024
        ) THEN jsonb_build_object('handshake',cfg.settings->'handshake', 'method',cfg.settings->'ssMethod','password',cfg.settings->'ssPassword') END)::jsonb AS shadowtls_options,
       COALESCE(CASE WHEN octet_length(to_jsonb(h)->>'server_description') <= 800 THEN to_jsonb(h)->>'server_description' END, '')::text AS server_description,
       (COALESCE(octet_length(to_jsonb(h)->>'server_description'), 0) > 800)::boolean AS description_unavailable,
       h.is_hidden,
       n.address AS node_address, n.name AS node_name, COALESCE(n.country_code, '')::text AS country,
       h.remark, COALESCE(h.address_override, b.public_host) AS advertised_host,
       COALESCE(h.port_override, b.public_port, b.port)::integer AS port,
       config_kind.subprotocol,
       -- Bound the serialized (uncompressed) projection. A malformed override
       -- becomes an unsupported host, without delaying unrelated revocations.
       (CASE WHEN octet_length(client.options::text) <= 32768 AND NOT EXISTS (
          SELECT 1 FROM jsonb_each(client.options) AS field(key, value)
           WHERE jsonb_typeof(field.value) IN ('array','object') AND field.key <> 'alpn'
       ) THEN client.options END)::jsonb AS options,
       (CASE WHEN octet_length(hysteria.options::text) <= 32768 THEN hysteria.options END)::jsonb AS hysteria_options,
       -- All six cipher names fit 32 bytes. A valid 128-unit UTF-16 key
       -- fits 384 UTF-8 bytes; Go checks its exact UTF-16 length.
       (CASE WHEN p.protocol = 'shadowsocks' AND jsonb_typeof(cfg.settings->'method') = 'string'
           AND octet_length(cfg.settings->>'method') <= 32
           AND (cfg.settings->>'method' NOT LIKE '2022-%' OR
                (COALESCE(jsonb_typeof(cfg.settings->'serverPsk'), 'null') IN ('null','string')
                 AND COALESCE(octet_length(cfg.settings->>'serverPsk'), 0) <= 384))
         THEN jsonb_build_object('method', cfg.settings->>'method', 'serverPsk',
              CASE WHEN cfg.settings->>'method' LIKE '2022-%' THEN cfg.settings->>'serverPsk' END)
        END)::jsonb AS shadowsocks_options
FROM hosts h JOIN profile_node_bindings b ON b.id = h.binding_id JOIN profiles p ON p.id = b.profile_id
JOIN nodes n ON n.id = b.node_id LEFT JOIN entries entry ON entry.node_id = n.id
LEFT JOIN chain_gates gate ON gate.node_id = n.id AND gate.entry_protocol = p.protocol
CROSS JOIN LATERAL (
    SELECT (CASE WHEN jsonb_typeof(p.config) = 'object' THEN p.config ELSE '{}'::jsonb END) ||
           (CASE WHEN jsonb_typeof(b.overrides) = 'object' THEN b.overrides ELSE '{}'::jsonb END) AS settings
) cfg
CROSS JOIN LATERAL (
    SELECT CASE WHEN COALESCE(cfg.settings->'subprotocol', 'null'::jsonb) = 'null'::jsonb THEN 'vless'
                WHEN jsonb_typeof(cfg.settings->'subprotocol') = 'string' AND octet_length(cfg.settings->>'subprotocol') <= 32
                THEN cfg.settings->>'subprotocol' ELSE '?' END::text AS subprotocol
) config_kind
CROSS JOIN LATERAL (
    SELECT CASE WHEN h.security_layer IN ('tls','none') THEN h.security_layer
           WHEN cfg.settings->>'security' IN ('tls','none') THEN cfg.settings->>'security'
           WHEN config_kind.subprotocol = 'vmess' THEN 'none' ELSE 'default' END AS layer,
           cfg.settings->>'network' AS network
) xray
CROSS JOIN LATERAL (
    SELECT CASE
      WHEN p.protocol = 'xray' AND config_kind.subprotocol IN ('vless','trojan','vmess') THEN jsonb_build_object(
         'network', cfg.settings->'network',
         'securityLayer', xray.layer,
         'sni', CASE WHEN config_kind.subprotocol <> 'vmess' OR xray.layer = 'tls' THEN
           COALESCE(to_jsonb(h.sni_override), CASE WHEN cfg.settings->>'realityMode' = 'self-steal' THEN to_jsonb(n.domain)
             WHEN cfg.settings->>'security' = 'tls' THEN cfg.settings->'tlsServerName'
             ELSE cfg.settings->'realityServerNames'->0 END) END,
         'shortId', CASE WHEN config_kind.subprotocol <> 'vmess' THEN cfg.settings->'realityShortIds'->0 END,
         'publicKey', CASE WHEN config_kind.subprotocol <> 'vmess' THEN cfg.settings->'realityPublicKey' END,
         'flow', CASE WHEN config_kind.subprotocol <> 'vmess' THEN cfg.settings->'flow' END,
         'fingerprint', CASE WHEN config_kind.subprotocol <> 'vmess' OR xray.layer = 'tls'
           THEN COALESCE(to_jsonb(h.fingerprint_override), cfg.settings->'fingerprint') END,
         'path', CASE WHEN config_kind.subprotocol <> 'vmess' OR xray.network IN ('ws','httpupgrade','xhttp')
           THEN COALESCE(to_jsonb(h.path_override), cfg.settings->'path') END,
         'hostHeader', CASE WHEN config_kind.subprotocol <> 'vmess' OR xray.network IN ('ws','httpupgrade','xhttp')
           THEN COALESCE(to_jsonb(h.host_header_override), cfg.settings->'host') END,
         'serviceName', CASE WHEN config_kind.subprotocol <> 'vmess' OR xray.network = 'grpc' THEN cfg.settings->'serviceName' END,
         'xhttpMode', CASE WHEN config_kind.subprotocol <> 'vmess' OR xray.network = 'xhttp' THEN cfg.settings->'xhttpMode' END,
         'alpn', CASE WHEN config_kind.subprotocol <> 'vmess' OR xray.layer = 'tls' THEN h.alpn END,
         'allowInsecure', CASE WHEN config_kind.subprotocol <> 'vmess' THEN h.allow_insecure END
       )
      WHEN p.protocol = 'naive' THEN jsonb_build_object('hostname',
        CASE WHEN h.address_override IS NULL THEN cfg.settings->'hostname' END)
      WHEN p.protocol = 'tuic' THEN jsonb_build_object('serverName', cfg.settings->'serverName', 'congestionControl', cfg.settings->'congestionControl')
      WHEN p.protocol = 'anytls' THEN jsonb_build_object('serverName', cfg.settings->'serverName')
      WHEN p.protocol = 'mieru' THEN jsonb_build_object('mtu', cfg.settings->'mtu')
      WHEN p.protocol = 'mtproto' THEN jsonb_build_object('domain', cfg.settings->'domain')
      -- Only readiness travels out of PostgreSQL. The header-protection key,
      -- obfuscation parameters, peer addresses and subnet are never selected.
      WHEN p.protocol = 'amneziawg' THEN jsonb_build_object(
        'awg3', COALESCE(p.awg_protocol = 3, false),
        'kind', CASE
          WHEN COALESCE(cfg.settings->'obfuscation','null'::jsonb) IN ('null','false','0','""')
            OR COALESCE(cfg.settings->'subnet','null'::jsonb) IN ('null','false','0','""') THEN 'skip'
          WHEN p.awg_protocol = 3 AND n.awg3_geometry IS NULL THEN 'awg-pending'
          WHEN p.awg_protocol = 3 AND jsonb_typeof(n.awg3_geometry->'headerProtectionKey') IS DISTINCT FROM 'string' THEN 'skip'
          WHEN jsonb_typeof(cfg.settings->'subnet') = 'string' AND
            cfg.settings->>'subnet' ~ '^(25[0-5]|2[0-4][0-9]|[01][0-9]{2}|[0-9]{1,2})([.](25[0-5]|2[0-4][0-9]|[01][0-9]{2}|[0-9]{1,2})){3}/(0?[89]|[12][0-9]|30)$' THEN 'amneziawg'
          ELSE 'awg-pending' END)
    END AS options
) client
CROSS JOIN LATERAL (
    SELECT CASE WHEN jsonb_typeof(cfg.settings->'obfsPassword') IN ('array','object') THEN '{}'::jsonb ELSE cfg.settings->'obfsPassword' END AS obfs,
           CASE WHEN jsonb_typeof(cfg.settings->'brutalUpMbps') IN ('array','object') THEN '{}'::jsonb ELSE cfg.settings->'brutalUpMbps' END AS server_up,
           CASE WHEN jsonb_typeof(cfg.settings->'brutalDownMbps') IN ('array','object') THEN '{}'::jsonb ELSE cfg.settings->'brutalDownMbps' END AS server_down,
           COALESCE(p.engine, p.protocol) = 'hysteria' AND NOT EXISTS (
               SELECT 1 FROM unnest(ARRAY['certPem','keyPem','host','certSha256','createdAt']) AS required(field)
               WHERE jsonb_typeof(n.hysteria_tls->required.field) IS DISTINCT FROM 'string'
                  OR n.hysteria_tls->>required.field = ''
           ) AS native_pair
) hy
CROSS JOIN LATERAL (
    SELECT (CASE WHEN p.protocol = 'hysteria' THEN jsonb_build_object(
          'obfs', CASE WHEN COALESCE(p.engine, 'hysteria') <> 'xray' THEN hy.obfs END,
          'serverUp', hy.server_up, 'serverDown', hy.server_down,
          'start', CASE WHEN jsonb_typeof(cfg.settings->'portHoppingStart') = 'number' THEN cfg.settings->'portHoppingStart' END,
          'end', CASE WHEN jsonb_typeof(cfg.settings->'portHoppingEnd') = 'number' THEN cfg.settings->'portHoppingEnd' END,
          'tlsHost', CASE WHEN hy.native_pair THEN n.hysteria_tls->>'host' END,
          'digest', CASE WHEN hy.native_pair THEN n.hysteria_tls->>'certSha256' END
       ) ELSE NULL END) AS options
) hysteria
WHERE NOT EXISTS (SELECT 1 FROM hidden_nodes hidden WHERE hidden.node_id = n.id)
  AND h.enabled AND b.enabled AND p.enabled AND n.deleted_at IS NULL AND n.status <> 'disabled'
ORDER BY date_trunc('milliseconds', n.created_at), b.port, b.id, h.priority, h.created_at, h.id;

-- name: DirectSettings :one
SELECT COALESCE((SELECT value FROM app_settings WHERE key = 'subscriptionEntryPoolSize'), 'null'::jsonb)::jsonb AS pool_size,
       (((SELECT value FROM app_settings WHERE key = 'subscriptionLinkShape') = '"per-node"'::jsonb) IS TRUE)::boolean AS per_node;

-- name: SubscriptionCascadePlans :many
SELECT c.id, c.name, c.auto_profile,
       (CASE WHEN EXISTS (SELECT 1 FROM cascade_directions d WHERE d.cascade_id = c.id) THEN 'directions'
             WHEN c.mode = 'balancer' THEN 'balancer' ELSE 'chain' END)::text AS shape
FROM cascades c WHERE c.enabled ORDER BY c.id;

-- name: SubscriptionCascadeExits :many
-- Only public display metadata. Node/outbound configurations and link keys
-- are never read. A legacy balancer numbers every hop before the ACL filter.
WITH legacy AS (
    SELECT h.cascade_id, h.node_id, h.position, c.mode,
           row_number() OVER (PARTITION BY h.cascade_id ORDER BY h.position DESC) AS last_hop,
           count(*) FILTER (WHERE h.position <> 0) OVER (PARTITION BY h.cascade_id ORDER BY h.position) AS exit_number
    FROM cascade_hops h JOIN cascades c ON c.id = h.cascade_id
    WHERE c.enabled AND NOT EXISTS (SELECT 1 FROM cascade_directions d WHERE d.cascade_id = c.id)
), exits AS (
    SELECT d.cascade_id, d.id AS exit_key, d.tag, COALESCE(d.country_code, dest.country_code, '')::text AS country,
           dest.name AS exit_name
    FROM cascade_directions d JOIN cascades c ON c.id = d.cascade_id AND c.enabled
    JOIN LATERAL (
        SELECT places.name, places.country_code FROM (
            SELECT n.name, n.country_code, 0 AS priority, n.id FROM cascade_direction_nodes dn
              JOIN nodes n ON n.id = dn.node_id WHERE dn.direction_id = d.id
            UNION ALL
            SELECT o.name, o.country_code, 1, o.id FROM named_outbounds o WHERE o.id = d.outbound_id
        ) places ORDER BY places.priority, places.id LIMIT 1
    ) dest ON true
    UNION ALL
    SELECT l.cascade_id, l.node_id, (CASE WHEN l.mode = 'balancer' THEN l.exit_number ELSE 1 END)::integer,
           COALESCE(n.country_code, '')::text, n.name
    FROM legacy l JOIN nodes n ON n.id = l.node_id
    WHERE (l.mode = 'balancer' AND l.position <> 0) OR (l.mode <> 'balancer' AND l.last_hop = 1)
)
SELECT e.cascade_id, e.exit_key, e.tag::integer AS tag, e.country::text AS country, e.exit_name::text AS exit_name
FROM exits e ORDER BY e.cascade_id, e.tag;

-- name: SubscriptionCascadeAccess :many
SELECT a.cascade_id, a.group_id, a.switched_off::boolean AS switched_off, a.exit_key::text AS exit_key
FROM (
    SELECT cascade_id, group_id, true AS switched_off, ''::text AS exit_key FROM group_cascades_off
    UNION ALL
    SELECT cascade_id, group_id, false, COALESCE(direction_id::text, exit_node_id::text, '') FROM group_cascade_exits
) a JOIN cascades c ON c.id = a.cascade_id AND c.enabled
ORDER BY a.cascade_id, a.group_id, a.switched_off, a.exit_key;

-- name: SubscriptionRoutePolicies :many
SELECT g.group_id, p.ordinal, p.name FROM group_route_policies g JOIN route_policies p ON p.id = g.policy_id
ORDER BY g.group_id, p.ordinal;

-- name: SubscriptionAWGPeers :many
SELECT peer.user_id, peer.profile_id FROM amneziawg_peers peer
 JOIN users u ON u.id = peer.user_id AND u.deleted_at IS NULL
 WHERE peer.profile_id = ANY(sqlc.arg(profile_ids)::uuid[])
 ORDER BY peer.user_id, peer.profile_id;

-- name: FullConfigSettings :one
SELECT COALESCE((SELECT value #>> '{}' FROM app_settings WHERE key='subscriptionDefaultFormat'
       AND value IN ('"plain"','"json"','"clash"','"singbox"','"xrayjson"','"xrayjson-array"','"xkeen"','"surge"','"quantumultx"','"loon"')), 'plain')::text AS default_format,
       COALESCE((SELECT value #>> '{}' FROM app_settings
       WHERE key='subscriptionRoutingPreset' AND value IN ('"ru-split"', '"cn-split"')), 'proxy-all')::text AS routing_preset,
       EXISTS (SELECT 1 FROM subscription_templates WHERE type='singbox' AND name='Default') AS singbox_default_override,
       EXISTS (SELECT 1 FROM subscription_templates WHERE type='mihomo' AND name='Default') AS mihomo_default_override,
       EXISTS (SELECT 1 FROM app_settings WHERE key='subscriptionTlsFragment' AND value='true'::jsonb) AS tls_fragment,
       (CASE WHEN octet_length(routing.active::text) <= 16777216 THEN routing.active END)::jsonb AS custom_rules,
       (CASE WHEN octet_length(lists.data::text) <= 4194304 THEN lists.data END)::jsonb AS domain_lists
FROM (
  SELECT jsonb_object_agg(b.bucket, COALESCE(arr.strings, '[]'::jsonb)) AS data
  FROM (VALUES ('direct'), ('block'), ('proxy')) AS b(bucket)
  LEFT JOIN app_settings s ON s.key = 'subscriptionCustomDomainLists'
  CROSS JOIN LATERAL (
    SELECT jsonb_agg(e.val ORDER BY e.ord) AS strings
    FROM jsonb_array_elements(CASE WHEN jsonb_typeof(s.value->b.bucket)='array'
                              THEN s.value->b.bucket ELSE '[]'::jsonb END) WITH ORDINALITY AS e(val,ord)
    WHERE jsonb_typeof(e.val)='string' AND e.val <> '""'::jsonb
  ) arr
) lists
CROSS JOIN LATERAL (
  SELECT COALESCE((SELECT value FROM app_settings WHERE key='subscriptionCustomRoutingRules'
                   AND jsonb_typeof(value)='array'), '[]'::jsonb) AS data
) stored_rules
CROSS JOIN LATERAL (
  -- JS accepts objects and arrays; a single scalar/null invalidates the list.
  SELECT CASE WHEN EXISTS (SELECT 1 FROM jsonb_array_elements(stored_rules.data) AS item(rule)
                           WHERE jsonb_typeof(item.rule) NOT IN ('object','array'))
              THEN '[]'::jsonb ELSE stored_rules.data END AS active
) routing;

-- name: FullConfigPresets :many
-- Notes and labels are internal operator metadata, only match and action are client-facing.
WITH assigned AS (
    SELECT u.custom_routing_preset_id AS id FROM users u WHERE u.deleted_at IS NULL AND u.custom_routing_preset_id IS NOT NULL
    UNION
    SELECT g.custom_routing_preset_id FROM groups g WHERE g.custom_routing_preset_id IS NOT NULL AND EXISTS (
      SELECT 1 FROM group_members m JOIN users u ON u.id=m.user_id WHERE m.group_id=g.id AND u.deleted_at IS NULL)
)
SELECT p.id, (CASE WHEN octet_length(r.client_rules::text) <= 134217728 THEN r.client_rules END)::jsonb AS rules
FROM assigned a JOIN routing_presets p ON p.id=a.id
CROSS JOIN LATERAL (
    SELECT COALESCE(jsonb_agg(jsonb_build_object('action',e.val->'action','match',e.val->'match') ORDER BY e.ord),'[]'::jsonb) AS client_rules
    FROM jsonb_array_elements(CASE WHEN jsonb_typeof(p.rules)='array' THEN p.rules ELSE '[]'::jsonb END)
      WITH ORDINALITY AS e(val,ord)
) r
ORDER BY p.id;

-- name: FullConfigDeviceLists :many
-- rule_entries and rule_name appeared after the initial Go schema snapshot.
-- Looking up these keys on the row keeps the same query valid on both versions.
SELECT g.name, g.kind, (CASE WHEN octet_length(entries.data::text) <= 33554432 THEN entries.data END)::jsonb AS entries
FROM geo_sets g
CROSS JOIN LATERAL (SELECT to_jsonb(g)->'rule_entries' AS data) entries
WHERE g.name = ANY(sqlc.arg(slugs)::text[]) AND to_jsonb(g)->>'rule_name' IS NOT NULL
ORDER BY g.name;

-- name: SubscriptionRequestRules :many
-- Preserve the first-match order of enabled rules, including exact priority ties.
-- A legacy oversized pattern stays in its slot: silently skipping it could
-- incorrectly select a later rule.
SELECT id, priority, format, template_name,
       (CASE WHEN octet_length(ua_pattern) <= 8192 THEN ua_pattern ELSE '' END)::text AS pattern,
       (octet_length(ua_pattern) > 8192)::boolean AS unavailable
FROM subscription_response_rules WHERE enabled
ORDER BY priority, created_at, id;

-- name: SubscriptionRequestTemplates :many
-- The active frame alone: no revision bodies, diagnostics or operator details.
-- The validated JS upper bound is 256 Ki UTF-16 units (up to 3 UTF-8 bytes
-- per unit). The reader checks the precise UTF-16 bound.
SELECT id, type, name,
       (CASE WHEN octet_length(body) <= 786432 THEN body ELSE '' END)::text AS body,
       (octet_length(body) > 786432)::boolean AS unavailable
FROM subscription_templates WHERE type IN ('singbox','mihomo','stash','clash','xray-json','xray-json-array')
ORDER BY type, name, id;
