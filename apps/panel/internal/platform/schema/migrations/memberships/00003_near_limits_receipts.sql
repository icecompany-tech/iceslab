-- A River job may outlive the attempt that actually delivered the message.
-- Store only the existing opaque destination key, UTC day and attempt identity.
CREATE TABLE IF NOT EXISTS panel.near_limits_receipts (
    recipient text NOT NULL CHECK (recipient <> ''),
    day date NOT NULL,
    job_id bigint NOT NULL CHECK (job_id > 0),
    attempt integer NOT NULL CHECK (attempt > 0),
    state text NOT NULL CHECK (state IN ('sending','unknown','confirmed')),
    touched_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (recipient, day)
);
