-- name: ListAddressInventoryNodes :many
SELECT id FROM nodes WHERE deleted_at IS NULL AND status IN ('online', 'degraded') ORDER BY id;

-- name: BeginAddressInventory :one
INSERT INTO panel.node_address_inventory (node_id, ticket, target)
SELECT id, 1, address
FROM nodes
WHERE id = @node_id AND deleted_at IS NULL AND status IN ('online', 'degraded')
ON CONFLICT (node_id) DO UPDATE
SET ticket = node_address_inventory.ticket + 1,
    target = excluded.target,
    unsupported = CASE WHEN node_address_inventory.target = excluded.target
                       THEN node_address_inventory.unsupported ELSE false END,
    snapshot = CASE WHEN node_address_inventory.target = excluded.target
                    THEN node_address_inventory.snapshot ELSE NULL END
RETURNING ticket;

-- name: SaveAddressInventory :execrows
UPDATE panel.node_address_inventory AS i
SET retired_generations = CASE WHEN i.generation IS NOT NULL AND i.generation <> sqlc.arg(generation)::uuid
                               THEN array_append(i.retired_generations, i.generation)
                               ELSE i.retired_generations END,
    generation = sqlc.arg(generation)::uuid,
    revision = CAST(sqlc.arg(revision)::text AS numeric),
    observed_at = sqlc.arg(observed_at)::timestamptz,
    snapshot = sqlc.arg(snapshot)::jsonb,
    first_confirmed_ips = sqlc.arg(confirmed_ips)::jsonb || i.first_confirmed_ips,
    failed = false,
    needs_new_snapshot = false,
    unsupported = false
FROM nodes AS n
WHERE i.node_id = @node_id AND i.ticket = @ticket
  AND n.id = i.node_id AND n.deleted_at IS NULL AND n.status IN ('online', 'degraded') AND n.address = i.target
  AND NOT (sqlc.arg(generation)::uuid = ANY (i.retired_generations))
  AND (i.generation IS NULL
    OR (i.generation = sqlc.arg(generation)::uuid AND i.revision < CAST(sqlc.arg(revision)::text AS numeric)
        AND i.observed_at <= sqlc.arg(observed_at)::timestamptz)
    OR (i.generation = sqlc.arg(generation)::uuid
        AND i.revision = CAST(sqlc.arg(revision)::text AS numeric)
        AND i.snapshot = sqlc.arg(snapshot)::jsonb
        AND i.failed AND NOT i.needs_new_snapshot)
    OR (i.generation <> sqlc.arg(generation)::uuid AND i.observed_at < sqlc.arg(observed_at)::timestamptz));

-- name: MarkAddressInventoryFailed :exec
UPDATE panel.node_address_inventory AS i
SET failed = true, unsupported = false, needs_new_snapshot = i.needs_new_snapshot OR sqlc.arg(needs_new)::boolean
FROM nodes AS n
WHERE i.node_id = @node_id AND i.ticket = @ticket
  AND n.id = i.node_id AND n.deleted_at IS NULL AND n.status IN ('online', 'degraded') AND n.address = i.target;

-- name: MarkAddressInventoryUnsupported :exec
UPDATE panel.node_address_inventory AS i
SET unsupported = true, needs_new_snapshot = true
FROM nodes AS n
WHERE i.node_id = @node_id AND i.ticket = @ticket
  AND n.id = i.node_id AND n.deleted_at IS NULL AND n.status IN ('online', 'degraded') AND n.address = i.target;

-- name: ReadAddressInventory :one
SELECT n.status IN ('online', 'degraded') AS enabled,
       COALESCE(i.unsupported, false) AS unsupported,
       COALESCE(i.failed, false) AS failed,
       COALESCE(i.expectation_version, 0)::bigint AS expectation_version,
       i.snapshot,
       COALESCE(i.first_confirmed_ips, '{}'::jsonb)::text AS baseline,
       COALESCE((SELECT jsonb_object_agg(e.address_id, host(e.expected_ip))
                 FROM panel.node_address_expectations e WHERE e.node_id = n.id), '{}'::jsonb)::text AS expectations
FROM nodes AS n
LEFT JOIN panel.node_address_inventory AS i ON i.node_id = n.id AND i.target = n.address
WHERE n.id = @node_id AND n.deleted_at IS NULL;

-- name: ReadAddressInventoryLocked :one
WITH locked_nodes AS (
    SELECT n.id, n.status, n.address
    FROM nodes AS n
    WHERE n.id = @node_id AND n.deleted_at IS NULL
    FOR SHARE
), locked_inventory AS (
    SELECT i.node_id, i.unsupported, i.failed, i.expectation_version,
           i.snapshot, i.first_confirmed_ips
    FROM panel.node_address_inventory AS i
    JOIN locked_nodes AS n ON n.id = i.node_id AND n.address = i.target
    FOR SHARE
), locked_expectations AS (
    SELECT e.node_id, e.address_id, host(e.expected_ip) AS expected_ip
    FROM panel.node_address_expectations AS e
    WHERE e.node_id = @node_id
    FOR SHARE
)
SELECT n.status IN ('online', 'degraded') AS enabled,
       COALESCE(i.unsupported, false) AS unsupported,
       COALESCE(i.failed, false) AS failed,
       COALESCE(i.expectation_version, 0)::bigint AS expectation_version,
       i.snapshot,
       COALESCE(i.first_confirmed_ips, '{}'::jsonb)::text AS baseline,
       COALESCE((SELECT jsonb_object_agg(e.address_id, e.expected_ip)
                 FROM locked_expectations AS e WHERE e.node_id = n.id), '{}'::jsonb)::text AS expectations
FROM locked_nodes AS n
LEFT JOIN locked_inventory AS i ON i.node_id = n.id;

-- name: ReadFreshAddressInventories :many
SELECT i.snapshot,
       COALESCE(i.first_confirmed_ips, '{}'::jsonb)::text AS baseline,
       COALESCE((SELECT jsonb_object_agg(e.address_id, host(e.expected_ip))
                 FROM panel.node_address_expectations e WHERE e.node_id = n.id), '{}'::jsonb)::text AS expectations
FROM panel.node_address_inventory i
JOIN nodes n ON n.id = i.node_id AND n.address = i.target
WHERE n.deleted_at IS NULL AND n.status IN ('online', 'degraded')
  AND NOT i.unsupported AND NOT i.failed AND i.snapshot IS NOT NULL
  AND i.observed_at > sqlc.arg(cutoff)::timestamptz AND i.observed_at <= sqlc.arg(now)::timestamptz;

-- name: LockAddressExpectationInventory :one
SELECT i.snapshot, i.expectation_version
FROM panel.node_address_inventory i
JOIN nodes n ON n.id = i.node_id AND n.address = i.target
WHERE i.node_id = @node_id AND n.deleted_at IS NULL AND n.status IN ('online', 'degraded')
  AND NOT i.unsupported AND NOT i.failed AND i.snapshot IS NOT NULL
  AND i.generation = @generation AND i.revision = CAST(sqlc.arg(revision)::text AS numeric)
  AND i.expectation_version = @expectation_version
  AND i.observed_at > sqlc.arg(cutoff)::timestamptz AND i.observed_at <= sqlc.arg(now)::timestamptz
FOR UPDATE OF i FOR SHARE OF n;

-- name: SetAddressExpectation :exec
INSERT INTO panel.node_address_expectations (node_id, address_id, expected_ip)
VALUES (@node_id, @address_id, CAST(sqlc.arg(expected_ip)::text AS inet))
ON CONFLICT (node_id, address_id) DO UPDATE SET expected_ip = excluded.expected_ip;

-- name: ClearAddressExpectation :exec
DELETE FROM panel.node_address_expectations WHERE node_id = @node_id AND address_id = @address_id;

-- name: AdvanceAddressExpectationVersion :exec
UPDATE panel.node_address_inventory SET expectation_version = expectation_version + 1
WHERE node_id = @node_id;
