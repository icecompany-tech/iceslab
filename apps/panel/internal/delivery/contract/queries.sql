-- name: Fetches :many
SELECT u.id::uuid AS user_id,
       EXISTS (SELECT 1 FROM subscription_request_history r WHERE r.user_id = u.id AND r.requested_at > @after::timestamptz) AS after,
       EXISTS (SELECT 1 FROM subscription_request_history r2 WHERE r2.user_id = u.id) AS ever
FROM unnest(@user_ids::uuid[]) AS u(id);
-- name: LastRequest :many
SELECT user_agent, requested_at
FROM subscription_request_history
WHERE user_id = @user_id
ORDER BY requested_at DESC
LIMIT 1;

-- name: EnabledRules :many
SELECT name, ua_pattern, format, template_name
FROM subscription_response_rules
WHERE enabled
ORDER BY priority, created_at, id;

-- name: PruneSubscriptionRequests :execrows
DELETE FROM subscription_request_history WHERE requested_at < sqlc.arg(cutoff)::timestamptz;

-- name: PruneSubscriptionEvents :execrows
DELETE FROM subscription_events WHERE created_at < sqlc.arg(cutoff)::timestamptz;
