-- name: TryLockNativeGRE :one
SELECT pg_try_advisory_lock(hashtextextended('iceslab.nativegre:' || sqlc.arg(link_id)::uuid::text, 0))::boolean AS locked;

-- name: UnlockNativeGRE :one
SELECT pg_advisory_unlock(hashtextextended('iceslab.nativegre:' || sqlc.arg(link_id)::uuid::text, 0))::boolean AS unlocked;

-- name: ReadNativeGRERecord :one
SELECT link_id, revision, plan_sha256, plan, valid_until, status, entry_probe, exit_probe, entry_revoked, exit_revoked
FROM panel.native_gre_journal
WHERE link_id = sqlc.arg(link_id)::uuid;

-- name: SaveNativeGRERecord :execrows
INSERT INTO panel.native_gre_journal AS old (
    link_id, revision, plan_sha256, plan, valid_until, status, entry_probe, exit_probe, entry_revoked, exit_revoked
)
SELECT sqlc.arg(link_id)::uuid, sqlc.arg(revision)::bigint, sqlc.arg(plan_sha256)::text, sqlc.arg(plan)::jsonb,
       sqlc.arg(valid_until)::timestamptz, sqlc.arg(status)::text, sqlc.narg(entry_probe)::jsonb, sqlc.narg(exit_probe)::jsonb,
       sqlc.arg(entry_revoked)::boolean, sqlc.arg(exit_revoked)::boolean
WHERE sqlc.arg(status)::text = 'applying'
   OR EXISTS (SELECT FROM panel.native_gre_journal WHERE link_id = sqlc.arg(link_id)::uuid)
ON CONFLICT (link_id) DO UPDATE SET
    revision = EXCLUDED.revision,
    plan_sha256 = EXCLUDED.plan_sha256,
    plan = EXCLUDED.plan,
    valid_until = EXCLUDED.valid_until,
    status = EXCLUDED.status,
    entry_probe = EXCLUDED.entry_probe,
    exit_probe = EXCLUDED.exit_probe,
    entry_revoked = EXCLUDED.entry_revoked,
    exit_revoked = EXCLUDED.exit_revoked
WHERE (old.revision = EXCLUDED.revision AND old.plan_sha256 = EXCLUDED.plan_sha256
       AND old.plan = EXCLUDED.plan AND old.valid_until = EXCLUDED.valid_until
       AND (NOT old.entry_revoked OR EXCLUDED.entry_revoked)
       AND (NOT old.exit_revoked OR EXCLUDED.exit_revoked)
       AND CASE old.status
           WHEN 'applying' THEN EXCLUDED.status IN ('applying', 'active', 'revoking', 'revoked')
           WHEN 'active' THEN EXCLUDED.status IN ('revoking', 'revoked')
               OR (EXCLUDED.status = 'active' AND old.entry_probe = EXCLUDED.entry_probe AND old.exit_probe = EXCLUDED.exit_probe)
           WHEN 'revoking' THEN EXCLUDED.status IN ('revoking', 'revoked')
           WHEN 'revoked' THEN EXCLUDED.status = 'revoked'
           ELSE false END)
   OR (old.revision < EXCLUDED.revision AND old.status = 'revoked' AND EXCLUDED.status = 'applying'
       AND old.plan->>'pairId' = EXCLUDED.plan->>'pairId'
       AND old.plan->'entry'->>'nodeId' = EXCLUDED.plan->'entry'->>'nodeId'
       AND old.plan->'exit'->>'nodeId' = EXCLUDED.plan->'exit'->>'nodeId');

-- name: ListNativeGRERecovery :many
SELECT link_id, valid_until FROM panel.native_gre_journal
WHERE (status IN ('applying', 'revoking') OR (status = 'active' AND valid_until <= sqlc.arg(as_of)::timestamptz))
  AND (sqlc.arg(after_link)::uuid = '00000000-0000-0000-0000-000000000000'::uuid
       OR (valid_until, link_id) > (sqlc.arg(after_until)::timestamptz, sqlc.arg(after_link)::uuid))
ORDER BY valid_until, link_id
LIMIT sqlc.arg(batch_size)::integer;

-- name: LockNativeGREAllocationPair :exec
SELECT pg_advisory_xact_lock(
    hashtextextended('iceslab.nativegre.allocation-pair:' || sqlc.arg(pair_id)::uuid::text, 0)
);


-- name: LockNativeGREAllocationNode :exec
SELECT pg_advisory_xact_lock(
    hashtextextended('iceslab.nativegre.allocation-node:' || sqlc.arg(node_id)::uuid::text, 0)
);

-- name: ListNativeGREAllocationClaims :many
SELECT link_id, revision, plan_sha256, plan, valid_until, status, entry_probe, exit_probe, entry_revoked, exit_revoked
FROM panel.native_gre_journal
WHERE link_id = sqlc.arg(link_id)::uuid
   OR (status <> 'revoked' AND (
       plan->>'pairId' = sqlc.arg(pair_id)::uuid::text
       OR plan->'entry'->>'nodeId' IN (sqlc.arg(first_node)::text, sqlc.arg(second_node)::text)
       OR plan->'exit'->>'nodeId' IN (sqlc.arg(first_node)::text, sqlc.arg(second_node)::text)
   ))
ORDER BY link_id;

-- name: BindNativeGREAWG :execrows
INSERT INTO panel.native_gre_awg AS old (link_id, revision, proof)
VALUES (sqlc.arg(link_id)::uuid, sqlc.arg(revision)::bigint, sqlc.arg(proof)::jsonb)
ON CONFLICT (link_id) DO UPDATE SET revision = EXCLUDED.revision, proof = EXCLUDED.proof
WHERE old.revision < EXCLUDED.revision;

-- name: ReadNativeGREAWG :one
SELECT revision, proof
FROM panel.native_gre_awg
WHERE link_id = sqlc.arg(link_id)::uuid;

-- name: ListActiveNativeGREAWG :many
SELECT j.link_id
FROM panel.native_gre_journal j
JOIN panel.native_gre_awg a USING (link_id)
WHERE j.status = 'active' AND j.link_id > sqlc.arg(after_link)::uuid
ORDER BY j.link_id
LIMIT sqlc.arg(batch_size)::integer;

-- name: ReadNativeGREPair :one
SELECT pair_id, version, approved, entry_node_id, exit_node_id, entry_outer, exit_outer
FROM panel.native_gre_pairs
WHERE pair_id = sqlc.arg(pair_id)::uuid;

-- name: CreateNativeGREPair :execrows
INSERT INTO panel.native_gre_pairs (
    pair_id, version, approved, entry_node_id, exit_node_id, entry_outer, exit_outer
) VALUES (
    sqlc.arg(pair_id)::uuid, 1, true, sqlc.arg(entry_node_id)::uuid, sqlc.arg(exit_node_id)::uuid,
    sqlc.arg(entry_outer)::text, sqlc.arg(exit_outer)::text
)
ON CONFLICT DO NOTHING;

-- name: SetNativeGREPairApproval :execrows
UPDATE panel.native_gre_pairs
SET approved = sqlc.arg(approved)::boolean, version = version + 1
WHERE pair_id = sqlc.arg(pair_id)::uuid
  AND version = sqlc.arg(expected)::bigint AND version < 9007199254740991
  AND entry_node_id = sqlc.arg(entry_node_id)::uuid AND exit_node_id = sqlc.arg(exit_node_id)::uuid
  AND entry_outer = sqlc.arg(entry_outer)::text AND exit_outer = sqlc.arg(exit_outer)::text
  AND approved <> sqlc.arg(approved)::boolean;

-- name: RotateNativeGREPair :execrows
UPDATE panel.native_gre_pairs p
SET entry_outer = sqlc.arg(entry_outer)::text, exit_outer = sqlc.arg(exit_outer)::text,
    version = p.version + 1
WHERE p.pair_id = sqlc.arg(pair_id)::uuid
  AND p.version = sqlc.arg(expected)::bigint AND p.version < 9007199254740991
  AND NOT p.approved
  AND p.entry_node_id = sqlc.arg(entry_node_id)::uuid AND p.exit_node_id = sqlc.arg(exit_node_id)::uuid
  AND (p.entry_outer <> sqlc.arg(entry_outer)::text OR p.exit_outer <> sqlc.arg(exit_outer)::text)
  AND NOT EXISTS (
      SELECT FROM panel.native_gre_journal j
      WHERE j.plan->>'pairId' = p.pair_id::text
        AND (j.status <> 'revoked' OR NOT j.entry_revoked OR NOT j.exit_revoked)
  );
