-- +goose Up
-- Existing observations remain historical only. No live expectation can
-- match the empty sentinel used for a run predating this migration.
ALTER TABLE panel.ip_check_runs
    ADD COLUMN source_expectation_version text NOT NULL DEFAULT '';
ALTER TABLE panel.ip_check_runs ALTER COLUMN source_expectation_version DROP DEFAULT;

-- +goose Down
ALTER TABLE panel.ip_check_runs DROP COLUMN source_expectation_version;
