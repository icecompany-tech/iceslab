-- +goose Up
CREATE SCHEMA IF NOT EXISTS panel;

CREATE TABLE panel.native_gre_journal (
    link_id uuid PRIMARY KEY,
    revision bigint NOT NULL CHECK (revision > 0),
    plan_sha256 text NOT NULL CHECK (plan_sha256 ~ '^[0-9a-f]{64}$'),
    plan jsonb NOT NULL CHECK (jsonb_typeof(plan) = 'object'),
    valid_until timestamptz NOT NULL,
    status text NOT NULL CHECK (status IN ('applying', 'active', 'revoking', 'revoked')),
    entry_probe jsonb,
    exit_probe jsonb,
    entry_revoked boolean NOT NULL DEFAULT false,
    exit_revoked boolean NOT NULL DEFAULT false,
    CHECK ((entry_probe IS NOT NULL) = (status = 'active')),
    CHECK ((exit_probe IS NOT NULL) = (status = 'active')),
    CHECK (status IN ('revoking', 'revoked') OR NOT (entry_revoked OR exit_revoked)),
    CHECK ((status = 'revoked') = (entry_revoked AND exit_revoked))
);

CREATE INDEX native_gre_journal_recovery
    ON panel.native_gre_journal (valid_until, link_id) WHERE status <> 'revoked';

-- +goose Down
DROP TABLE panel.native_gre_journal;
