-- name: RecentEvents :many
SELECT id, user_id, event_type, created_at FROM subscription_events ORDER BY created_at DESC LIMIT 10;
