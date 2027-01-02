-- +goose Up
-- Consume a bot operation in the same transaction that starts the apply.
-- Never store the request, the account mapping or the exported configuration.
CREATE TABLE panel.awg_owner_issues (
    operation_id uuid PRIMARY KEY,
    accepted_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX awg_owner_issues_gc ON panel.awg_owner_issues (accepted_at);

-- +goose Down
DROP TABLE panel.awg_owner_issues;
