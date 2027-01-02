-- name: TouchJournalDevice :batchexec
UPDATE hwid_user_devices
SET last_seen_at = sqlc.arg(seen_at)::timestamptz,
    client_family = COALESCE(NULLIF(sqlc.arg(client_family)::text, ''), client_family)
WHERE user_id = sqlc.arg(user_id)::uuid
  AND encode(sha256(convert_to(user_id::text, 'UTF8') || decode('00', 'hex') || convert_to(hwid, 'UTF8')), 'hex') = sqlc.arg(device_hash)::text
  AND last_seen_at <= sqlc.arg(seen_at)::timestamptz
  AND first_seen_at <= sqlc.arg(seen_at)::timestamptz;
