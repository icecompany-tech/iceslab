-- Run before upgrading agents, against a read-only snapshot of the panel DB.
-- psql -X -v ON_ERROR_STOP=1 -f apps/panel/internal/catalog/xhttp_preflight.sql
-- Expect zero rows. Each row is a profile or effective binding to review.
-- No names, addresses, user data, keys, or original values are returned.
-- Null clears an inherited setting. Include disabled profiles and bindings
-- so a later re-enable cannot surprise the operator.
BEGIN READ ONLY;
WITH candidates AS (
    SELECT p.id AS profile_id, NULL::uuid AS binding_id, p.config AS cfg,
           '{}'::jsonb AS overrides
    FROM public.profiles p
    WHERE p.protocol = 'xray'
    UNION ALL
    SELECT p.id, b.id, p.config || COALESCE(NULLIF(b.overrides, 'null'::jsonb), '{}'::jsonb),
           b.overrides
    FROM public.profiles p
    JOIN public.profile_node_bindings b ON b.profile_id = p.id
    WHERE p.protocol = 'xray'
)
SELECT c.profile_id, c.binding_id,
       CASE WHEN c.overrides ? required.field THEN 'overrides' ELSE 'config' END AS source,
       required.field, required.expected
FROM candidates c
CROSS JOIN (VALUES ('tcpUserTimeout', 120000),
                   ('tcpKeepAliveIdle', 120),
                   ('tcpKeepAliveInterval', 30)) AS required(field, expected)
WHERE lower(c.cfg ->> 'network') IN ('xhttp', 'splithttp')
  AND c.cfg -> required.field NOT IN ('null'::jsonb, to_jsonb(required.expected))
ORDER BY c.profile_id, c.binding_id NULLS FIRST, required.field;
COMMIT;
