-- name: QueueSummary :one
SELECT count(*) FILTER (WHERE state IN ('discarded','cancelled')) AS failed_count,
       count(*) FILTER (WHERE state IN ('available','pending')) AS waiting_count,
       count(*) FILTER (WHERE state='running') AS active_count,
       count(*) FILTER (WHERE state='scheduled' OR (queue='notifications' AND state='retryable')) AS delayed_count,
       count(*) FILTER (WHERE state='completed') AS completed_count,
       count(*) FILTER (WHERE state='completed' AND finalized_at >= now()-interval '24 hours') AS completed_24h_count
FROM panel.river_job
WHERE queue = ANY(@queues::text[]);

-- name: QueuePausedAt :one
SELECT paused_at
FROM panel.river_queue
WHERE name = @queue;

-- name: LockFailedJobs :one
SELECT count(*) FROM (
    SELECT id FROM panel.river_job
    WHERE id = ANY(@ids::bigint[]) AND queue = ANY(@queues::text[])
      AND state IN ('discarded', 'cancelled')
    ORDER BY id FOR UPDATE
) AS jobs;
