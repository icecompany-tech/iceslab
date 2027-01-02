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
       ARRAY(SELECT fmt FROM unnest(ARRAY['json','wgconf','amneziavpn','xkeen','outline','surge','quantumultx','loon']::text[]) AS supported(fmt)
              WHERE fmt = ANY(h.disable_for_formats))::text[] AS client_format_blocks,
       ((h.path_override IS NOT NULL OR jsonb_typeof(cfg.settings->'path') = 'string') IS TRUE)::boolean AS has_client_path,
       ((h.host_header_override IS NOT NULL OR jsonb_typeof(cfg.settings->'host') = 'string') IS TRUE)::boolean AS has_client_host_header,
       (('stash' = ANY(h.disable_for_formats)) IS TRUE)::boolean AS stash_disabled,
       (('clash-legacy' = ANY(h.disable_for_formats)) IS TRUE)::boolean AS clash_legacy_disabled,
       (('xrayjson' = ANY(h.disable_for_formats)) IS TRUE)::boolean AS xray_json_disabled,
       (('xrayjson-array' = ANY(h.disable_for_formats)) IS TRUE)::boolean AS xray_json_array_disabled,
       (CASE WHEN p.protocol='hysteria' AND COALESCE(octet_length((cfg.settings->'portHoppingStart')::text),0) <= 256
              AND COALESCE(octet_length((cfg.settings->'portHoppingEnd')::text),0) <= 256
              AND COALESCE(jsonb_typeof(cfg.settings->'portHoppingStart'),'null') NOT IN ('array','object')
              AND COALESCE(jsonb_typeof(cfg.settings->'portHoppingEnd'),'null') NOT IN ('array','object')
         THEN jsonb_build_array(cfg.settings->'portHoppingStart',cfg.settings->'portHoppingEnd') END)::jsonb AS surge_hopping,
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
       (CASE WHEN octet_length(public_fields.data::text) <= 32768 AND NOT EXISTS (
          SELECT 1 FROM jsonb_each(public_fields.data) AS item(key,val) WHERE jsonb_typeof(item.val)='object'
          OR (jsonb_typeof(item.val)='array' AND item.key NOT IN ('alpn','disableForFormats'))
       ) THEN public_fields.data END)::jsonb AS public_json,
       h.is_hidden,
       n.address AS node_address, n.name AS node_name, COALESCE(n.country_code, '')::text AS country,
       COALESCE(region.code, '')::text AS region_code,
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
       -- Only client directives. Never include the WireGuard private key from the profile
       -- or an unrecognised node field, including objects nested in malformed overrides.
       (CASE WHEN client.options->>'kind' = 'amneziawg'
              AND jsonb_typeof(cfg.settings->'obfuscation')='object'
              AND COALESCE(jsonb_typeof(cfg.settings->'serverPublicKey'),'null') IN ('string','null')
              AND COALESCE(octet_length(cfg.settings->>'serverPublicKey'),0) <= 512
              AND awg_obf.valid AND (p.awg_protocol IS DISTINCT FROM 3 OR awg_geometry.valid)
         THEN jsonb_build_object('serverPublicKey',COALESCE(cfg.settings->>'serverPublicKey',''),
            'obfuscation',awg_obf.data,
            'geometry3',CASE WHEN p.awg_protocol=3 THEN awg_geometry.data END,
            'geometryHasExtra',p.awg_protocol=3 AND n.awg3_geometry IS DISTINCT FROM awg_geometry.data)
        END)::jsonb AS awg_material,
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
LEFT JOIN regions region ON region.id = n.region_id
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
           -- Match the agent after binding overrides, keeping other values and JSON types intact.
           CASE WHEN p.protocol = 'xray' AND lower(cfg.settings->>'network') IN ('xhttp', 'splithttp')
                THEN '"xhttp"'::jsonb ELSE cfg.settings->'network' END AS network,
           p.protocol='xray' AND config_kind.subprotocol IN ('vless','vmess','trojan') AS is_transport
) xray
-- Only fields copied to Fastify's public endpoint object. SQL NULL is absent;
-- the JSON literal null is a value for optional properties such as path.
CROSS JOIN LATERAL (
  SELECT jsonb_object_agg(items.key, items.val) AS data FROM (VALUES
    ('engine', to_jsonb(COALESCE(p.engine, CASE WHEN p.protocol='shadowsocks' THEN 'xray'
      WHEN p.protocol IN ('tuic','shadowtls','anytls') THEN 'singbox' ELSE p.protocol END))),
    ('alpn', COALESCE(to_jsonb(h.alpn), '[]'::jsonb)),
    ('allowInsecure', to_jsonb(COALESCE(h.allow_insecure,false))),
    ('securityLayer', to_jsonb(CASE WHEN xray.is_transport THEN xray.layer
      WHEN h.security_layer IN ('tls','none') THEN h.security_layer ELSE 'default' END)),
    ('disableForFormats', COALESCE(to_jsonb(h.disable_for_formats), '[]'::jsonb)),
    ('publicKey', CASE WHEN xray.is_transport THEN cfg.settings->'realityPublicKey' END),
    ('shortId', CASE WHEN xray.is_transport THEN cfg.settings->'realityShortIds'->0 END),
    ('sni', CASE WHEN xray.is_transport THEN COALESCE(to_jsonb(h.sni_override),
      CASE WHEN cfg.settings->>'realityMode'='self-steal' THEN to_jsonb(n.domain)
      WHEN cfg.settings->>'security'='tls' THEN cfg.settings->'tlsServerName'
      ELSE cfg.settings->'realityServerNames'->0 END) END),
    ('flow', CASE WHEN xray.is_transport THEN cfg.settings->'flow' END),
    ('fingerprint', CASE WHEN xray.is_transport THEN COALESCE(to_jsonb(h.fingerprint_override),cfg.settings->'fingerprint') END),
    ('path', CASE WHEN xray.is_transport THEN COALESCE(to_jsonb(h.path_override),cfg.settings->'path') END),
    ('hostHeader', CASE WHEN xray.is_transport THEN COALESCE(to_jsonb(h.host_header_override),cfg.settings->'host') END),
    ('serviceName', CASE WHEN xray.is_transport THEN cfg.settings->'serviceName' END),
    ('xhttpMode', CASE WHEN xray.is_transport AND (xray.network #>> '{}') = 'xhttp' THEN cfg.settings->'xhttpMode' END),
    -- Only presence and the empty states of the shared core credential.
    ('obfsState', CASE WHEN p.protocol='hysteria' AND COALESCE(p.engine,'hysteria')<>'xray' AND cfg.settings ? 'obfsPassword' THEN to_jsonb(
        CASE cfg.settings->'obfsPassword' WHEN 'null'::jsonb THEN 'null' WHEN '""'::jsonb THEN 'empty' ELSE 'unavailable' END) END),
    ('portHoppingStart', CASE WHEN p.protocol='hysteria' THEN cfg.settings->'portHoppingStart' END),
    ('portHoppingEnd', CASE WHEN p.protocol='hysteria' THEN cfg.settings->'portHoppingEnd' END),
    ('mtu', CASE WHEN p.protocol='mieru' THEN cfg.settings->'mtu' END)
  ) items(key,val) WHERE items.val IS NOT NULL
) public_fields
CROSS JOIN LATERAL (
    SELECT CASE
      WHEN p.protocol = 'xray' AND config_kind.subprotocol IN ('vless','trojan','vmess') THEN jsonb_build_object(
         'network', xray.network,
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
         'path', CASE WHEN config_kind.subprotocol <> 'vmess' OR (xray.network #>> '{}') IN ('ws','httpupgrade','xhttp')
           THEN COALESCE(to_jsonb(h.path_override), cfg.settings->'path') END,
         'hostHeader', CASE WHEN config_kind.subprotocol <> 'vmess' OR (xray.network #>> '{}') IN ('ws','httpupgrade','xhttp')
           THEN COALESCE(to_jsonb(h.host_header_override), cfg.settings->'host') END,
         'serviceName', CASE WHEN config_kind.subprotocol <> 'vmess' OR (xray.network #>> '{}') = 'grpc' THEN cfg.settings->'serviceName' END,
         'xhttpMode', CASE WHEN config_kind.subprotocol <> 'vmess' OR (xray.network #>> '{}') = 'xhttp' THEN cfg.settings->'xhttpMode' END,
         'alpn', CASE WHEN config_kind.subprotocol <> 'vmess' OR xray.layer = 'tls' THEN h.alpn END,
         'allowInsecure', CASE WHEN config_kind.subprotocol <> 'vmess' THEN h.allow_insecure END
       )
      WHEN p.protocol = 'naive' THEN jsonb_build_object('hostname',
        CASE WHEN h.address_override IS NULL THEN cfg.settings->'hostname' END)
      WHEN p.protocol = 'tuic' THEN jsonb_build_object('serverName', cfg.settings->'serverName', 'congestionControl', cfg.settings->'congestionControl')
      WHEN p.protocol = 'anytls' THEN jsonb_build_object('serverName', cfg.settings->'serverName')
      WHEN p.protocol = 'mieru' THEN jsonb_build_object('mtu', cfg.settings->'mtu')
      WHEN p.protocol = 'mtproto' THEN jsonb_build_object('domain', cfg.settings->'domain')
      -- Keep link readiness separate from the bounded client profile above.
      -- SubscriptionAWGPeers reads authorized peer addresses separately.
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
    SELECT COALESCE(jsonb_object_agg(k.name, o.value) FILTER (WHERE o.value IS NOT NULL
             AND jsonb_typeof(o.value) IN ('number','string','null') AND octet_length(o.value::text) <= 1024), '{}'::jsonb) AS data,
           bool_and(o.value IS NULL OR jsonb_typeof(o.value) IN ('number','string','null') AND octet_length(o.value::text) <= 1024) AS valid
    FROM unnest(ARRAY['jc','jmin','jmax','s1','s2','s3','s4','h1','h2','h3','h4','i1','i2','i3','i4','i5']) AS k(name)
    CROSS JOIN LATERAL (SELECT cfg.settings->'obfuscation'->k.name AS value) o
    WHERE p.protocol='amneziawg'
) awg_obf
CROSS JOIN LATERAL (
    SELECT COALESCE(jsonb_object_agg(k.name, o.value) FILTER (WHERE o.value IS NOT NULL
             AND jsonb_typeof(o.value) IN ('number','string','boolean','null') AND octet_length(o.value::text) <= 1024), '{}'::jsonb) AS data,
           bool_and(o.value IS NULL OR jsonb_typeof(o.value) IN ('number','string','boolean','null') AND octet_length(o.value::text) <= 1024) AS valid
    FROM unnest(ARRAY['mtu','jc','jmin','jmax','s1','s2','s3','s4','h1','h2','h3','h4','i1','i2','i3','i4','i5','headerProtectionKey',
                      'contentPaddingAddition','rekeyAfterTime','rekeyTimeout','rejectAfterTime','keepaliveTimeout','maxHandshakeAttempts','randomTrailers']) AS k(name)
    CROSS JOIN LATERAL (SELECT n.awg3_geometry->k.name AS value) o
    WHERE p.protocol='amneziawg' AND p.awg_protocol=3
) awg_geometry
CROSS JOIN LATERAL (
    SELECT CASE WHEN jsonb_typeof(cfg.settings->'obfsPassword') IN ('array','object') THEN '{}'::jsonb ELSE cfg.settings->'obfsPassword' END AS obfs,
           CASE WHEN jsonb_typeof(cfg.settings->'brutalUpMbps') IN ('array','object') THEN '{}'::jsonb ELSE cfg.settings->'brutalUpMbps' END AS server_up,
           CASE WHEN jsonb_typeof(cfg.settings->'brutalDownMbps') IN ('array','object') THEN '{}'::jsonb ELSE cfg.settings->'brutalDownMbps' END AS server_down,
           COALESCE(p.engine, p.protocol) IN ('hysteria','singbox') AND NOT EXISTS (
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
WHERE (sqlc.narg(subscriber_id)::uuid IS NULL OR EXISTS (
    SELECT 1 FROM group_members gm
    JOIN group_profiles gp ON gp.group_id=gm.group_id AND gp.profile_id=b.profile_id
    WHERE gm.user_id=sqlc.narg(subscriber_id)::uuid
      AND (NOT EXISTS (SELECT 1 FROM group_hosts gh WHERE gh.group_id=gm.group_id)
           OR EXISTS (SELECT 1 FROM group_hosts gh WHERE gh.group_id=gm.group_id AND gh.host_id=h.id))
))
  AND NOT EXISTS (SELECT 1 FROM hidden_nodes hidden WHERE hidden.node_id = n.id)
  AND h.enabled AND b.enabled AND p.enabled AND n.deleted_at IS NULL AND n.status <> 'disabled'
ORDER BY date_trunc('milliseconds', n.created_at), b.port, b.id, h.priority, h.created_at, h.id;

-- name: DirectSettings :one
SELECT COALESCE((SELECT value FROM app_settings WHERE key = 'subscriptionEntryPoolSize'), 'null'::jsonb)::jsonb AS pool_size,
       (((SELECT value FROM app_settings WHERE key = 'subscriptionLinkShape') = '"per-node"'::jsonb) IS TRUE)::boolean AS per_node,
       COALESCE((
         SELECT jsonb_object_agg(key, value)
         FROM app_settings
         WHERE key IN ('subscriptionProfileTitle', 'brandName', 'subscriptionSupportUrl',
                       'subscriptionAnnounceTemplate', 'subscriptionUpdateIntervalHours')
           AND CASE
             WHEN key = 'subscriptionUpdateIntervalHours' THEN
               jsonb_typeof(value) = 'number' AND octet_length(value::text) <= 32
             WHEN jsonb_typeof(value) = 'string' THEN
               octet_length(value #>> '{}') <= CASE key
                 WHEN 'subscriptionProfileTitle' THEN 384
                 WHEN 'brandName' THEN 192
                 WHEN 'subscriptionSupportUrl' THEN 765
                 WHEN 'subscriptionAnnounceTemplate' THEN 1536
               END
             ELSE false
           END
       ), '{}'::jsonb)::jsonb AS public_headers,
       COALESCE((
         SELECT jsonb_object_agg(s.key, CASE WHEN s.key = 'subscriptionDeadTexts' THEN (
           SELECT jsonb_object_agg(state.name, texts.localized)
           FROM (VALUES ('expired'), ('limited'), ('disabled')) AS state(name)
           CROSS JOIN LATERAL (
             SELECT jsonb_object_agg(lang.code, s.value #> ARRAY[state.name, lang.code]) AS localized
             FROM (VALUES ('ru'), ('en')) AS lang(code)
             WHERE jsonb_typeof(s.value #> ARRAY[state.name, lang.code]) = 'string'
                 AND octet_length(s.value #>> ARRAY[state.name, lang.code]) <= 1200
           ) AS texts
           WHERE texts.localized IS NOT NULL
         ) ELSE s.value END)
         FROM app_settings s
         WHERE s.key IN ('defaultLocale', 'subscriptionPageLocale', 'subscriptionPublicHost',
                         'subscriptionPageApps', 'subscriptionDeadTexts')
           AND CASE s.key
             WHEN 'defaultLocale' THEN s.value IN ('"ru"'::jsonb, '"en"'::jsonb)
             WHEN 'subscriptionPageLocale' THEN s.value IN ('"ru"'::jsonb, '"en"'::jsonb)
             WHEN 'subscriptionPublicHost' THEN
               jsonb_typeof(s.value) = 'string' AND octet_length(s.value #>> '{}') <= 253
             WHEN 'subscriptionPageApps' THEN
               CASE WHEN jsonb_typeof(s.value) = 'array'
                 THEN jsonb_array_length(s.value) <= 21 AND octet_length(s.value::text) <= 512
                 ELSE false END
             WHEN 'subscriptionDeadTexts' THEN jsonb_typeof(s.value) = 'object'
             ELSE false
           END
       ), '{}'::jsonb)::jsonb AS page_settings;

-- name: SubscriptionCascadePlans :many
SELECT c.id, c.name, c.auto_profile,
       (EXISTS (SELECT 1 FROM cascade_directions d
                WHERE d.cascade_id = c.id AND d.link_params->>'underlay' = 'gre')
        OR EXISTS (SELECT 1 FROM cascade_positions p
                   WHERE p.cascade_id = c.id AND p.link_params->>'underlay' = 'gre'
                     AND (EXISTS (SELECT 1 FROM cascade_positions next_p
                                  WHERE next_p.cascade_id = c.id AND next_p.position > p.position)
                          OR EXISTS (SELECT 1 FROM cascade_directions d
                                     JOIN cascade_direction_nodes dn ON dn.direction_id = d.id
                                     WHERE d.cascade_id = c.id
                                       AND COALESCE(d.link_params->>'underlay', '') = ''))))::boolean AS gre,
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
-- Use the chain gate computed for each live candidate in DirectCandidates.
-- One membership must grant the profile, the host and the chain together.
WITH candidates AS (
    SELECT h.id AS host_id, b.profile_id, source.gate_id
    FROM (SELECT unnest(sqlc.arg(host_ids)::uuid[]) AS host_id,
                 unnest(sqlc.arg(gate_ids)::uuid[]) AS gate_id) source
    JOIN hosts h ON h.id=source.host_id
    JOIN profile_node_bindings b ON b.id=h.binding_id
)
SELECT peer.user_id, peer.profile_id, (CASE WHEN EXISTS (
    SELECT 1 FROM group_members m
    JOIN group_profiles gp ON gp.group_id=m.group_id
    JOIN candidates c ON c.profile_id=gp.profile_id
    WHERE m.user_id=peer.user_id AND c.profile_id=peer.profile_id
      AND (NOT EXISTS (SELECT 1 FROM group_hosts gh WHERE gh.group_id=m.group_id)
           OR EXISTS (SELECT 1 FROM group_hosts gh WHERE gh.group_id=m.group_id AND gh.host_id=c.host_id))
      AND NOT EXISTS (SELECT 1 FROM group_cascades_off off_gate
                      WHERE off_gate.group_id=m.group_id AND off_gate.cascade_id=c.gate_id)
    ) THEN peer.ip ELSE '' END)::text AS ip
FROM amneziawg_peers peer
 JOIN users u ON u.id = peer.user_id AND u.deleted_at IS NULL
 WHERE peer.profile_id = ANY(sqlc.arg(profile_ids)::uuid[])
   AND (sqlc.narg(subscriber_id)::uuid IS NULL OR peer.user_id=sqlc.narg(subscriber_id)::uuid)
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
