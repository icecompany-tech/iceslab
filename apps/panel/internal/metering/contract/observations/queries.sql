-- name: SampleUsers :many
SELECT DISTINCT user_id FROM torrent_samples WHERE at>= @since::timestamptz;

-- name: Attempts :one
WITH people AS (
 SELECT unnest(@users::uuid[]) AS id,unnest(@usernames::text[]) AS name,unnest(@disabled_flags::boolean[]) AS disabled
), fleet AS (
 SELECT unnest(@nodes::uuid[]) AS id,unnest(@node_names::text[]) AS name
), grouped AS (
 SELECT u.id AS "userId",u.name AS username,n.id AS "nodeId",n.name AS "nodeName",'xray'::text AS engine,
   max(s.at) AS "lastAttemptAt",sum(s.attempts)::bigint AS count,u.disabled,
   coalesce((array_agg(s.action ORDER BY s.at DESC,s.sample_id DESC) FILTER (WHERE s.action!='record'))[1],'record') AS action,
   (array_agg(jsonb_build_object('at',s.at,'threshold',s.policy_threshold,'windowHours',s.policy_window_hours,'attempts',s.observed_count)
       ORDER BY s.at DESC,s.sample_id DESC) FILTER (WHERE s.action!='record' AND s.policy_threshold IS NOT NULL))[1] AS "actionDetails",
   (SELECT coalesce(sum(other.attempts),0)>= @threshold::int FROM torrent_samples other WHERE other.user_id=u.id AND other.at>= @window_start::timestamptz) AS "thresholdReached"
 FROM torrent_samples s JOIN people u ON u.id=s.user_id JOIN fleet n ON n.id=s.node_id
 WHERE s.at>= @since::timestamptz AND (strpos(lower(u.name),lower(@search::text))>0 OR strpos(lower(n.name),lower(@search::text))>0)
 GROUP BY u.id,u.name,u.disabled,n.id,n.name
), visible AS (SELECT * FROM grouped WHERE NOT @disabled_only::boolean OR disabled),
 page AS (SELECT * FROM visible ORDER BY "lastAttemptAt" DESC,"userId","nodeId" OFFSET @skip::int LIMIT @take::int)
SELECT coalesce((SELECT jsonb_agg(to_jsonb(page) ORDER BY "lastAttemptAt" DESC,"userId","nodeId") FROM page),'[]'::jsonb)::jsonb AS rows,
 (SELECT count(*) FROM visible)::bigint AS total,(SELECT count(*) FROM grouped)::bigint AS all_rows,
 (SELECT count(*) FROM grouped WHERE disabled)::bigint AS disabled_rows;

-- name: SaveObservationSamples :many
WITH input(node_id,sample_id,user_id,at,attempts) AS (
    SELECT unnest(@nodes::uuid[]), unnest(@ids::text[]), unnest(@users::uuid[]),
           unnest(@times::timestamptz[]), unnest(@counts::int4[])
)
INSERT INTO torrent_samples(node_id,sample_id,user_id,at,attempts)
SELECT node_id,sample_id,user_id,at,attempts FROM input
ON CONFLICT (node_id,sample_id) DO UPDATE
SET attempts=EXCLUDED.attempts
WHERE torrent_samples.user_id=EXCLUDED.user_id
  AND torrent_samples.at=EXCLUDED.at
  AND torrent_samples.attempts < EXCLUDED.attempts
RETURNING node_id,sample_id,user_id,at;

-- name: PruneObservationSamples :execrows
DELETE FROM torrent_samples WHERE at < @cutoff;

-- name: ObservationWindow :one
SELECT COALESCE(sum(attempts),0)::bigint AS total,
       COALESCE(bool_or(action <> 'record'),false)::boolean AS acted
FROM torrent_samples WHERE user_id = @user_id AND at >= @since;

-- name: AnnotateObservation :execrows
UPDATE torrent_samples SET action = @action, policy_threshold = @threshold::bigint,
    policy_window_hours = @hours::integer, observed_count = @observed::bigint
WHERE node_id = @node_id AND sample_id = @sample_id AND user_id = @user_id;
