-- name: ClaimNearLimitsReceipt :execrows
INSERT INTO panel.near_limits_receipts (recipient,day,job_id,attempt,state)
VALUES (sqlc.arg(recipient)::text,sqlc.arg(day)::text::date,sqlc.arg(job_id)::bigint,sqlc.arg(attempt)::integer,'sending')
ON CONFLICT (recipient,day) DO NOTHING;

-- name: ReadNearLimitsReceiptState :one
SELECT state
FROM panel.near_limits_receipts
WHERE recipient=sqlc.arg(recipient)::text AND day=sqlc.arg(day)::text::date;

-- name: MarkNearLimitsReceiptUnknown :execrows
UPDATE panel.near_limits_receipts
SET state='unknown',touched_at=clock_timestamp()
WHERE recipient=sqlc.arg(recipient)::text AND day=sqlc.arg(day)::text::date
  AND job_id=sqlc.arg(job_id)::bigint AND attempt<sqlc.arg(attempt)::integer AND state='sending';

-- name: DeleteNearLimitsReceipt :execrows
DELETE FROM panel.near_limits_receipts
WHERE recipient=sqlc.arg(recipient)::text AND day=sqlc.arg(day)::text::date
  AND job_id=sqlc.arg(job_id)::bigint AND attempt=sqlc.arg(attempt)::integer AND state='sending';

-- name: FinalizeNearLimitsReceipt :execrows
UPDATE panel.near_limits_receipts
SET state=sqlc.arg(state)::text,touched_at=clock_timestamp()
WHERE recipient=sqlc.arg(recipient)::text AND day=sqlc.arg(day)::text::date
  AND job_id=sqlc.arg(job_id)::bigint AND attempt=sqlc.arg(attempt)::integer AND state='sending';
