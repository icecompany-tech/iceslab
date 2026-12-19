ALTER TABLE nodes ADD COLUMN core_recipes jsonb NOT NULL DEFAULT '{}'::jsonb;
CREATE TABLE node_core_installations (
  id uuid PRIMARY KEY,
  node_id uuid NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
  operator_id uuid NOT NULL,
  engine text NOT NULL,
  intent jsonb NOT NULL,
  ticket text NOT NULL,
  expires_at timestamptz(6) NOT NULL,
  status text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','running','succeeded','failed','interrupted')),
  accepted boolean NOT NULL DEFAULT false,
  reachable boolean,
  version text,
  tools_version text,
  code text,
  created_at timestamptz(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
  updated_at timestamptz(6) NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX node_core_installations_node_id_created_at_idx ON node_core_installations(node_id, created_at);
CREATE UNIQUE INDEX node_core_installations_one_active ON node_core_installations(node_id) WHERE status IN ('queued','running');
