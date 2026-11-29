ALTER TABLE "torrent_samples"
  ADD COLUMN "policy_threshold" INTEGER,
  ADD COLUMN "policy_window_hours" INTEGER,
  ADD COLUMN "observed_count" BIGINT;
