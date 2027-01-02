-- +goose Up
CREATE TABLE panel.native_gre_awg (
    link_id uuid PRIMARY KEY REFERENCES panel.native_gre_journal(link_id) ON DELETE CASCADE,
    revision bigint NOT NULL CHECK (revision > 0),
    proof jsonb NOT NULL CHECK (jsonb_typeof(proof) = 'object')
);

-- +goose Down
-- Serialize against Reserve and recovery through the end of goose's transaction.
LOCK TABLE panel.native_gre_journal, panel.native_gre_awg IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (
        SELECT FROM panel.native_gre_awg a
        JOIN panel.native_gre_journal j USING (link_id)
        WHERE j.status <> 'revoked' OR NOT j.entry_revoked OR NOT j.exit_revoked
    ) THEN
        RAISE EXCEPTION 'cannot discard unwithdrawn AWG route bindings' USING ERRCODE='55000';
    END IF;
END;
$$;
-- +goose StatementEnd
DROP TABLE panel.native_gre_awg;
