-- name: RequestAgents :many
SELECT user_agent, count(*) AS requests FROM subscription_request_history
WHERE requested_at >= @since::timestamptz GROUP BY user_agent;

-- name: RequestHours :many
SELECT extract(hour FROM requested_at AT TIME ZONE 'UTC')::int AS hour_utc, count(*) AS requests
FROM subscription_request_history WHERE requested_at >= @since::timestamptz GROUP BY 1;

-- name: DistinctRequestUsers :one
SELECT count(DISTINCT user_id) FROM subscription_request_history WHERE requested_at >= @since::timestamptz;

-- name: RequestedUserIDs :many
SELECT DISTINCT user_id FROM subscription_request_history WHERE requested_at >= @since::timestamptz;

-- name: RequestList :one
WITH roster AS (
  SELECT unnest(@user_ids::uuid[]) AS id, unnest(@user_names::text[]) AS username
), families AS (
  SELECT unnest(@patterns::text[]) AS re, unnest(@labels::text[]) AS name,
         generate_series(1,cardinality(@labels::text[])) AS priority
), history AS (
  SELECT r.id,r.user_id,u.username,r.requested_at AS at,r.user_agent AS "userAgent",r.format,r.request_ip AS address,
         CASE WHEN r.user_agent IS NULL OR r.user_agent ~ '^[[:space:]]*$' THEN 'Unknown'
              ELSE coalesce((SELECT f.name FROM families f WHERE r.user_agent ~* f.re ORDER BY f.priority LIMIT 1),'Other') END AS client
  FROM subscription_request_history r JOIN roster u ON u.id=r.user_id WHERE r.requested_at >= @since::timestamptz
), filtered AS (
  SELECT * FROM history WHERE (@client::text='' OR client= @client::text)
    AND strpos(lower(concat_ws(' ',username,client,format,"userAgent",address)),lower(@search::text))>0
), page AS (
  SELECT id,username,at,"userAgent",format,address,client FROM filtered
  ORDER BY at DESC,id DESC OFFSET @skip::int LIMIT @take::int
), clients AS (
  SELECT client,count(*) AS count FROM filtered GROUP BY client
), hours AS (
  SELECT extract(hour FROM at AT TIME ZONE 'UTC')::int AS hour,count(*) AS count FROM filtered GROUP BY 1
)
SELECT coalesce((SELECT jsonb_agg(jsonb_build_object('id',id::text,'username',username,
          'at',to_char(at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'),
          'userAgent',"userAgent",'format',format,'address',address,'client',client) ORDER BY at DESC,id DESC) FROM page),'[]'::jsonb)::jsonb AS rows,
       (SELECT count(*) FROM filtered)::bigint AS total,
       (SELECT count(DISTINCT user_id) FROM filtered)::bigint AS users,
       coalesce((SELECT jsonb_agg(to_jsonb(clients) ORDER BY count DESC,client) FROM clients),'[]'::jsonb)::jsonb AS clients,
       ARRAY(SELECT coalesce(h.count,0)::bigint FROM generate_series(0,23) bucket
             LEFT JOIN hours h ON h.hour=bucket ORDER BY bucket)::bigint[] AS by_hour_utc;
