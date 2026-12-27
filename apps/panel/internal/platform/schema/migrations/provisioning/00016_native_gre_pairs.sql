-- +goose Up
CREATE TABLE panel.native_gre_pairs (
    pair_id uuid PRIMARY KEY,
    version bigint NOT NULL CHECK (version BETWEEN 1 AND 9007199254740991),
    approved boolean NOT NULL,
    entry_node_id uuid NOT NULL,
    exit_node_id uuid NOT NULL,
    entry_outer text NOT NULL,
    exit_outer text NOT NULL,
    UNIQUE (entry_node_id, exit_node_id),
    CHECK ('00000000-0000-0000-0000-000000000000'::uuid NOT IN (pair_id, entry_node_id, exit_node_id)),
    CHECK (entry_node_id <> exit_node_id AND entry_outer <> exit_outer),
    CHECK (family(entry_outer::inet) = 4 AND host(entry_outer::inet) = entry_outer AND entry_outer <> '0.0.0.0'),
    CHECK (family(exit_outer::inet) = 4 AND host(exit_outer::inet) = exit_outer AND exit_outer <> '0.0.0.0')
);

CREATE TABLE panel.native_gre_pair_history (
    pair_id uuid NOT NULL REFERENCES panel.native_gre_pairs(pair_id),
    version bigint NOT NULL CHECK (version BETWEEN 1 AND 9007199254740991),
    approved boolean NOT NULL,
    entry_node_id uuid NOT NULL,
    exit_node_id uuid NOT NULL,
    entry_outer text NOT NULL,
    exit_outer text NOT NULL,
    PRIMARY KEY (pair_id, version)
);

-- +goose StatementBegin
CREATE FUNCTION panel.record_native_gre_pair_update() RETURNS trigger
LANGUAGE plpgsql AS $body$
BEGIN
    IF ROW(NEW.pair_id, NEW.entry_node_id, NEW.exit_node_id)
       IS DISTINCT FROM ROW(OLD.pair_id, OLD.entry_node_id, OLD.exit_node_id)
    THEN
        RAISE EXCEPTION 'native GRE pair identity is immutable' USING ERRCODE = '23514';
    END IF;
    IF NEW.version <> OLD.version + 1 THEN
        RAISE EXCEPTION 'native GRE pair update must advance the version once' USING ERRCODE = '23514';
    END IF;

    IF ROW(NEW.entry_outer, NEW.exit_outer) IS DISTINCT FROM ROW(OLD.entry_outer, OLD.exit_outer) THEN
        IF OLD.approved OR NEW.approved OR EXISTS (
            SELECT FROM panel.native_gre_journal j
            WHERE j.plan->>'pairId' = OLD.pair_id::text
              AND (j.status <> 'revoked' OR NOT j.entry_revoked OR NOT j.exit_revoked)
        ) THEN
            RAISE EXCEPTION 'native GRE address rotation requires a revoked pair and closed links' USING ERRCODE = '23514';
        END IF;
    END IF;

    INSERT INTO panel.native_gre_pair_history (
        pair_id, version, approved, entry_node_id, exit_node_id, entry_outer, exit_outer
    ) VALUES (
        OLD.pair_id, OLD.version, OLD.approved, OLD.entry_node_id, OLD.exit_node_id, OLD.entry_outer, OLD.exit_outer
    );
    RETURN NEW;
END;
$body$;
-- +goose StatementEnd
CREATE TRIGGER record_native_gre_pair_update
    BEFORE UPDATE ON panel.native_gre_pairs
    FOR EACH ROW EXECUTE FUNCTION panel.record_native_gre_pair_update();

-- +goose Down
LOCK TABLE panel.native_gre_pairs, panel.native_gre_pair_history IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $body$
BEGIN
    IF EXISTS (SELECT FROM panel.native_gre_pairs) OR EXISTS (SELECT FROM panel.native_gre_pair_history) THEN
        RAISE EXCEPTION 'cannot discard native GRE pair approval history' USING ERRCODE = '55000';
    END IF;
END;
$body$;
-- +goose StatementEnd
DROP TRIGGER record_native_gre_pair_update ON panel.native_gre_pairs;
DROP FUNCTION panel.record_native_gre_pair_update();
DROP TABLE panel.native_gre_pair_history;
DROP TABLE panel.native_gre_pairs;
