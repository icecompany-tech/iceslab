-- name: GeoPins :many
SELECT node_id, version_id
FROM node_geo_pins
WHERE geo_set_id = @geo_set_id AND node_id = ANY(@node_ids::uuid[]);

-- name: NodeSync :many
SELECT id, last_inbound_sync_at, last_inbound_sync_error, desired_revision, applied_revision, config_changed_at
FROM nodes
WHERE id = ANY(@ids::uuid[]);

-- name: TryMembershipDeliveryLock :one
SELECT pg_try_advisory_lock(hashtextextended(@lock_name::text, 0))::boolean;

-- name: TryMembershipReadLock :one
SELECT pg_try_advisory_lock_shared(hashtextextended(@lock_name::text, 0))::boolean;

-- name: LimitPeerPreparationWait :exec
SELECT set_config('lock_timeout', '500ms', true), set_config('statement_timeout', '2s', true);

-- name: ReleaseDeliveryLocks :exec
SELECT pg_advisory_unlock_all();

-- name: NextMembershipRevision :one
SELECT nextval('panel.membership_delivery_fence')::bigint;

-- name: EntryRosterEpoch :one
SELECT epoch FROM panel.entry_roster_epochs WHERE node_id = sqlc.arg(node_id);

-- name: RememberEntryRosterEpoch :exec
INSERT INTO panel.entry_roster_epochs (node_id, epoch)
VALUES (sqlc.arg(node_id), sqlc.arg(epoch))
ON CONFLICT (node_id) DO UPDATE SET epoch = EXCLUDED.epoch;

-- name: ForgetEntryRosterEpoch :exec
DELETE FROM panel.entry_roster_epochs WHERE node_id = sqlc.arg(node_id);

-- name: BumpInboundRevision :one
UPDATE nodes SET desired_revision = desired_revision + 1, config_changed_at = statement_timestamp()
WHERE id = sqlc.arg(node_id)::uuid AND deleted_at IS NULL
RETURNING desired_revision;

-- name: ConfirmInboundRevision :execrows
UPDATE nodes SET applied_revision = sqlc.arg(revision)::bigint,
                 last_inbound_sync_at = sqlc.arg(built_at)::timestamptz,
                 last_inbound_sync_error = NULL
WHERE id = sqlc.arg(node_id)::uuid AND deleted_at IS NULL AND status <> 'disabled'
  AND desired_revision >= sqlc.arg(revision)::bigint
  AND applied_revision < sqlc.arg(revision)::bigint;

-- name: RecordInboundRetirement :exec
INSERT INTO panel.inbound_retirements(node_id, revision, target, built_at, generation)
VALUES (@node_id::uuid, @revision::bigint, @target::text, @built_at::timestamptz, @generation::uuid)
ON CONFLICT (node_id) DO UPDATE SET
    revision = excluded.revision, target = excluded.target, built_at = excluded.built_at,
    generation = excluded.generation;

-- name: RefuseInboundRevision :exec
UPDATE nodes SET last_inbound_sync_error = sqlc.arg(problem)::jsonb
WHERE id = sqlc.arg(node_id)::uuid AND deleted_at IS NULL AND status <> 'disabled'
  AND desired_revision = sqlc.arg(revision)::bigint AND applied_revision < sqlc.arg(revision)::bigint;

-- name: MoveGeoPin :execrows
INSERT INTO node_geo_pins(node_id,geo_set_id,version_id,updated_at) VALUES(sqlc.arg(node_id),sqlc.arg(set_id),sqlc.arg(version_id),now())
ON CONFLICT(node_id,geo_set_id) DO UPDATE SET version_id=EXCLUDED.version_id,updated_at=now()
WHERE node_geo_pins.version_id <> EXCLUDED.version_id;

-- name: RecordNodeEdit :exec
-- Use transaction time to match the node edit's link_changed_at.
UPDATE nodes SET desired_revision = desired_revision + 1, config_changed_at = now()
WHERE id = @id AND deleted_at IS NULL;
