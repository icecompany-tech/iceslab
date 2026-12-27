-- name: GetCheckHead :one
SELECT check_name, version, digest
FROM panel.ip_check_heads
WHERE check_name = sqlc.arg(check_name)::text
  AND node_id = sqlc.arg(node_id)::text
  AND address_id = sqlc.arg(address_id)::text
FOR UPDATE;

-- name: InsertCheckHead :exec
INSERT INTO panel.ip_check_heads(check_name, node_id, address_id, version, digest)
VALUES (sqlc.arg(check_name)::text, sqlc.arg(node_id)::text, sqlc.arg(address_id)::text,
        sqlc.arg(version)::bigint, sqlc.arg(digest)::text);

-- name: UpdateCheckHead :execrows
UPDATE panel.ip_check_heads
SET version = sqlc.arg(version)::bigint,
    digest = sqlc.arg(digest)::text,
    updated_at = clock_timestamp()
WHERE check_name = sqlc.arg(check_name)::text
  AND node_id = sqlc.arg(node_id)::text
  AND address_id = sqlc.arg(address_id)::text
  AND version = sqlc.arg(expected_version)::bigint;

-- name: InsertCheckDefinition :exec
INSERT INTO panel.ip_check_definitions
    (check_name, node_id, address_id, version, digest, schema_version, mode,
     source_ip, expected_public_ip, route_id, dns_route_id, timeout_nanos,
     ttl_nanos, params)
VALUES (sqlc.arg(check_name)::text, sqlc.arg(node_id)::text, sqlc.arg(address_id)::text,
        sqlc.arg(version)::bigint, sqlc.arg(digest)::text,
        sqlc.arg(schema_version)::integer, sqlc.arg(mode)::text,
        sqlc.arg(source_ip)::inet, NULLIF(sqlc.arg(expected_public_ip)::text, '')::inet,
        sqlc.arg(route_id)::text, sqlc.arg(dns_route_id)::text,
        sqlc.arg(timeout_nanos)::bigint, sqlc.arg(ttl_nanos)::bigint,
        sqlc.arg(params)::jsonb);

-- name: GetCheckDefinition :one
SELECT check_name, node_id, address_id, version, digest, schema_version, mode,
       host(source_ip)::text AS source_ip,
       COALESCE(host(expected_public_ip), '')::text AS expected_public_ip,
       route_id, dns_route_id, timeout_nanos, ttl_nanos, params
FROM panel.ip_check_definitions
WHERE check_name = sqlc.arg(check_name)::text
  AND node_id = sqlc.arg(node_id)::text
  AND address_id = sqlc.arg(address_id)::text
  AND version = sqlc.arg(version)::bigint;

-- name: ListCheckDefinitions :many
SELECT check_name, node_id, address_id, version, digest, schema_version, mode,
       host(source_ip)::text AS source_ip,
       COALESCE(host(expected_public_ip), '')::text AS expected_public_ip,
       route_id, dns_route_id, timeout_nanos, ttl_nanos, params
FROM panel.ip_check_definitions
WHERE check_name = sqlc.arg(check_name)::text
  AND node_id = sqlc.arg(node_id)::text
  AND address_id = sqlc.arg(address_id)::text
ORDER BY version DESC
LIMIT 20;

-- name: LastObservedRuns :many
-- Keep private executor fields out of the operator projection. A late
-- arrival must not replace an observation taken more recently.
SELECT DISTINCT ON (r.check_version)
       r.check_version, r.check_digest, r.status, r.observed_at, r.expires_at,
       r.started_at, r.finished_at
FROM panel.ip_check_runs r
JOIN panel.ip_check_definitions d
  ON (d.check_name, d.node_id, d.address_id, d.version, d.digest)
   = (r.check_name, r.node_id, r.address_id, r.check_version, r.check_digest)
WHERE r.check_name = sqlc.arg(check_name)::text
  AND r.node_id = sqlc.arg(node_id)::text
  AND r.address_id = sqlc.arg(address_id)::text
ORDER BY r.check_version DESC, r.observed_at DESC, r.created_at DESC, r.run_id DESC
LIMIT 20;

-- name: LatestHeadRun :one
-- The caller already holds the target inventory and check head locks.
-- Never filter out negative, expired or mismatched evidence to find a pass.
SELECT run_id, check_digest, status, reason, observer_id, route_id,
       host(source_ip)::text AS source_ip,
       host(observed_public_ip)::text AS observed_public_ip,
       observed_at, expires_at, source_generation, source_revision, source_expectation_version
FROM panel.ip_check_runs
WHERE check_name = sqlc.arg(check_name)::text
  AND node_id = sqlc.arg(node_id)::text
  AND address_id = sqlc.arg(address_id)::text
  AND check_version = sqlc.arg(check_version)::bigint
ORDER BY observed_at DESC, created_at DESC, run_id DESC
LIMIT 1;

-- name: InsertCheckRun :execrows
INSERT INTO panel.ip_check_runs
    (run_id, check_name, node_id, address_id, check_version, check_digest, status, reason, value,
     observer_id, route_id, source_ip, observed_public_ip, observed_at,
     expires_at, started_at, finished_at, source_generation, source_revision, source_expectation_version)
VALUES (sqlc.arg(run_id)::text, sqlc.arg(check_name)::text, sqlc.arg(node_id)::text,
        sqlc.arg(address_id)::text, sqlc.arg(check_version)::bigint,
        sqlc.arg(check_digest)::text, sqlc.arg(status)::text, sqlc.arg(reason)::text,
        sqlc.arg(value)::text, sqlc.arg(observer_id)::text, sqlc.arg(route_id)::text,
        sqlc.arg(source_ip)::inet, sqlc.arg(observed_public_ip)::inet,
        sqlc.arg(observed_at)::timestamptz, sqlc.arg(expires_at)::timestamptz,
        sqlc.arg(started_at)::timestamptz, sqlc.arg(finished_at)::timestamptz,
        sqlc.arg(source_generation)::text, sqlc.arg(source_revision)::text, sqlc.arg(source_expectation_version)::text)
ON CONFLICT (run_id) DO NOTHING;

-- name: GetCheckRun :one
SELECT run_id, check_name, node_id, address_id, check_version, check_digest, status, reason, value,
       observer_id, route_id, host(source_ip)::text AS source_ip,
       host(observed_public_ip)::text AS observed_public_ip, observed_at,
       expires_at, started_at, finished_at, source_generation, source_revision, source_expectation_version
FROM panel.ip_check_runs
WHERE run_id = sqlc.arg(run_id)::text;

-- name: PruneCheckRuns :exec
WITH keep AS (
    SELECT run_id
    FROM panel.ip_check_runs
    WHERE check_name = sqlc.arg(check_name)::text
      AND node_id = sqlc.arg(node_id)::text
      AND address_id = sqlc.arg(address_id)::text
    ORDER BY check_version DESC, observed_at DESC, created_at DESC, run_id DESC
    LIMIT sqlc.arg(keep)::integer
)
DELETE FROM panel.ip_check_runs r
WHERE r.check_name = sqlc.arg(check_name)::text
  AND r.node_id = sqlc.arg(node_id)::text
  AND r.address_id = sqlc.arg(address_id)::text
  AND NOT EXISTS (SELECT 1 FROM keep WHERE keep.run_id = r.run_id);
