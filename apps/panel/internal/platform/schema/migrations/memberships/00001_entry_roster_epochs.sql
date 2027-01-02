CREATE SCHEMA IF NOT EXISTS panel;

CREATE TABLE IF NOT EXISTS panel.entry_roster_epochs (
    node_id uuid PRIMARY KEY,
    epoch text NOT NULL CHECK (epoch ~ '^[0-9a-f]{64}$')
);
