CREATE TABLE torrent_samples (
  node_id UUID NOT NULL REFERENCES nodes(id) ON DELETE CASCADE ON UPDATE CASCADE,
  sample_id CHAR(32) NOT NULL,
  user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE ON UPDATE CASCADE,
  at TIMESTAMPTZ(6) NOT NULL,
  attempts INTEGER NOT NULL CHECK (attempts > 0),
  CONSTRAINT torrent_samples_pkey PRIMARY KEY(node_id, sample_id)
);
CREATE INDEX torrent_samples_user_id_at_idx ON torrent_samples(user_id, at);
CREATE INDEX torrent_samples_at_idx ON torrent_samples(at);
