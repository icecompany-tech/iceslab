-- +goose Up
CREATE SCHEMA IF NOT EXISTS panel;
CREATE TABLE panel.gre_links (
    cascade_id uuid NOT NULL,
    from_node_id uuid NOT NULL,
    to_node_id uuid NOT NULL,
    link_id uuid NOT NULL UNIQUE,
    slot integer NOT NULL UNIQUE CHECK (slot BETWEEN 1 AND 4095),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    from_outer text NOT NULL,
    to_outer text NOT NULL,
    mtu integer NOT NULL CHECK (mtu BETWEEN 1280 AND 1476),
    withdrawn boolean NOT NULL DEFAULT false,
    PRIMARY KEY (cascade_id, from_node_id, to_node_id),
    CHECK (from_node_id <> to_node_id AND from_outer <> to_outer)
);

-- Unkeyed GRE can demultiplex only one active link for a given outer pair.
CREATE UNIQUE INDEX gre_links_active_outer_pair
    ON panel.gre_links (LEAST(from_outer, to_outer), GREATEST(from_outer, to_outer))
    WHERE NOT withdrawn;

-- +goose Down
DROP TABLE panel.gre_links;
