ALTER TABLE torrent_samples ADD COLUMN action VARCHAR(16) NOT NULL DEFAULT 'record'
  CHECK (action IN ('record','notify','disable'));
