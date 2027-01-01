-- Older successful apply replies attest only to revision counters. A
-- dedicated lease also needs evidence that external daemons were retired.
CREATE TABLE IF NOT EXISTS panel.inbound_retirements (
    node_id uuid PRIMARY KEY,
    revision bigint NOT NULL CHECK (revision > 0),
    target text NOT NULL CHECK (target <> ''),
    built_at timestamptz NOT NULL
);

-- A pre-generation receipt must never authorize a new process.
ALTER TABLE panel.inbound_retirements ADD COLUMN IF NOT EXISTS generation uuid
    NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
