-- +goose Up
CREATE TABLE panel.gre_attempts (
    link_id uuid PRIMARY KEY REFERENCES panel.gre_links(link_id) ON DELETE RESTRICT,
    state jsonb NOT NULL
);

-- +goose Down
DROP TABLE panel.gre_attempts;
