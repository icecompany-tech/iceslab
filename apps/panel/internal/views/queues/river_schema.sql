CREATE SCHEMA panel;

CREATE TABLE panel.river_job (
  id bigint NOT NULL,
  state text NOT NULL,
  queue text NOT NULL,
  finalized_at timestamptz
);

CREATE TABLE panel.river_queue (
  name text NOT NULL,
  paused_at timestamptz
);
