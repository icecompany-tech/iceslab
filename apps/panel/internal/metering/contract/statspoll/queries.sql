-- name: ClaimPoll :one
INSERT INTO node_stats_poll_cursors AS c (node_id,lease_token,lease_until)
VALUES (@node_id,@token,clock_timestamp()+interval '60 seconds')
ON CONFLICT (node_id) DO UPDATE SET (lease_token, lease_until) = (EXCLUDED.lease_token, EXCLUDED.lease_until)
WHERE (c.lease_until IS NULL OR c.lease_until <= clock_timestamp())
 AND (sqlc.narg(scheduled)::timestamptz IS NULL OR c.scheduled_at IS NULL OR c.scheduled_at < sqlc.narg(scheduled)::timestamptz)
RETURNING observation_id;

-- name: ReleasePoll :exec
UPDATE node_stats_poll_cursors SET lease_token=NULL,lease_until=NULL
WHERE node_id = @node_id AND lease_token = @token;

-- name: OwnPoll :one
SELECT node_id FROM node_stats_poll_cursors WHERE node_id = @node_id AND lease_token = @token FOR UPDATE;

-- name: FinishPoll :execrows
UPDATE node_stats_poll_cursors SET observation_id = @observation,scheduled_at=COALESCE(sqlc.narg(scheduled)::timestamptz,scheduled_at),lease_token=NULL,lease_until=NULL
WHERE node_id = @node_id AND lease_token = @token;
-- name: AddTraffic :exec
INSERT INTO user_traffic(user_id,used_traffic_bytes,lifetime_traffic_bytes,online_at,first_connected_at,last_connected_node_id)
VALUES (@user_id,@bytes,@bytes,@at,@at,@node_id)
ON CONFLICT (user_id) DO UPDATE SET
                used_traffic_bytes     = user_traffic.used_traffic_bytes + EXCLUDED.used_traffic_bytes,
                lifetime_traffic_bytes = user_traffic.lifetime_traffic_bytes + EXCLUDED.lifetime_traffic_bytes,
                first_connected_at     = COALESCE(user_traffic.first_connected_at, CASE
                  WHEN user_traffic.online_at IS NULL
                    AND user_traffic.last_connected_node_id IS NULL
                    AND user_traffic.used_traffic_bytes = 0
                    AND user_traffic.lifetime_traffic_bytes = 0
                  THEN CASE WHEN NOT EXISTS (
                    SELECT 1 FROM node_user_usage_history AS history
                    WHERE history.user_id = user_traffic.user_id
                  ) THEN EXCLUDED.first_connected_at END
                END),
                online_at              = GREATEST(user_traffic.online_at, EXCLUDED.online_at),
                last_connected_node_id = CASE
                  WHEN EXCLUDED.online_at IS NOT NULL AND (
                    user_traffic.online_at IS NULL OR EXCLUDED.online_at > user_traffic.online_at OR (
                      EXCLUDED.online_at = user_traffic.online_at AND (
                        user_traffic.last_connected_node_id IS NULL OR
                        EXCLUDED.last_connected_node_id < user_traffic.last_connected_node_id
                      )
                    )
                  ) THEN EXCLUDED.last_connected_node_id
                  ELSE user_traffic.last_connected_node_id
                END;
-- name: SaveBaseline :exec
INSERT INTO node_user_traffic_snapshot(node_id,user_id,protocol,engine,cum_in,cum_out,updated_at)
VALUES (@node_id,@user_id,@protocol,@engine,@cum_in,@cum_out,now())
ON CONFLICT(node_id,user_id,protocol,engine) DO UPDATE SET cum_in=EXCLUDED.cum_in,cum_out=EXCLUDED.cum_out,updated_at=now();

-- name: Baseline :one
SELECT cum_in,cum_out FROM node_user_traffic_snapshot WHERE node_id = @node_id AND user_id = @user_id AND protocol = @protocol AND engine = @engine;

-- name: ForgetLegacy :exec
DELETE FROM node_user_traffic_snapshot WHERE node_id = @node_id AND user_id = @user_id AND protocol='' AND engine='';

-- name: AddDaily :exec
INSERT INTO node_user_usage_history(node_id,date,user_id,bytes_in,bytes_out)
VALUES (@node_id,@day::date,@user_id,@bytes_in,@bytes_out)
ON CONFLICT(node_id,date,user_id) DO UPDATE SET bytes_in=node_user_usage_history.bytes_in+EXCLUDED.bytes_in,bytes_out=node_user_usage_history.bytes_out+EXCLUDED.bytes_out;

-- name: AddHourly :exec
INSERT INTO node_usage_history(node_id,hour,upload_bytes,download_bytes) VALUES (@node_id,@hour,@upload,@download)
ON CONFLICT(node_id,hour) DO UPDATE SET upload_bytes=node_usage_history.upload_bytes+EXCLUDED.upload_bytes,download_bytes=node_usage_history.download_bytes+EXCLUDED.download_bytes;

-- name: AddMinute :exec
INSERT INTO node_minute_traffic(node_id,minute,bytes) VALUES (@node_id,@minute,@bytes)
ON CONFLICT(node_id,minute) DO UPDATE SET bytes=node_minute_traffic.bytes+EXCLUDED.bytes;

-- name: LockTrafficParents :many
SELECT id FROM users WHERE id=ANY(@ids::uuid[]) ORDER BY id FOR KEY SHARE;

-- name: NodeCounters :one
SELECT counters FROM panel.node_counter_snapshots WHERE node_id = @node_id AND observation_id = @observation_id;

-- name: SaveNodeCounters :exec
INSERT INTO panel.node_counter_snapshots(node_id,observation_id,counters)
VALUES (@node_id,@observation_id,@counters)
ON CONFLICT(node_id) DO UPDATE SET observation_id=EXCLUDED.observation_id,counters=EXCLUDED.counters;

-- name: PruneOrphanNodeCounters :exec
DELETE FROM panel.node_counter_snapshots s
WHERE NOT EXISTS (SELECT FROM node_stats_poll_cursors c WHERE c.node_id=s.node_id);
