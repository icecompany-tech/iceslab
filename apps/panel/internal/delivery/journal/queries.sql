-- name: CheckJournalSchema :exec
SELECT stream_id, last_sequence, skipped_sequences FROM panel.subscription_journal_streams WHERE false;

-- name: OpenJournalStream :exec
INSERT INTO panel.subscription_journal_streams (stream_id, last_sequence)
VALUES (sqlc.arg(stream_id)::uuid, 0) ON CONFLICT (stream_id) DO NOTHING;

-- name: LockJournalStream :one
SELECT last_sequence FROM panel.subscription_journal_streams
WHERE stream_id = sqlc.arg(stream_id)::uuid FOR UPDATE;

-- name: ConfirmJournalStream :exec
UPDATE panel.subscription_journal_streams SET last_sequence = sqlc.arg(last_sequence)::bigint,
    skipped_sequences = skipped_sequences + sqlc.arg(skipped)::bigint
WHERE stream_id = sqlc.arg(stream_id)::uuid;

-- name: RecordJournalFetches :exec
INSERT INTO subscription_request_history (user_id, requested_at, format, request_ip, user_agent)
SELECT subject, seen_at, format, NULLIF(ip, ''), CASE WHEN has_agent THEN agent ELSE NULL END
FROM (
    SELECT unnest(sqlc.arg(user_ids)::uuid[]) AS subject, unnest(sqlc.arg(seen_at)::timestamptz[]) AS seen_at,
           unnest(sqlc.arg(formats)::text[]) AS format, unnest(sqlc.arg(request_ips)::text[]) AS ip,
           unnest(sqlc.arg(user_agents)::text[]) AS agent, unnest(sqlc.arg(has_agents)::boolean[]) AS has_agent
) AS fetched;
