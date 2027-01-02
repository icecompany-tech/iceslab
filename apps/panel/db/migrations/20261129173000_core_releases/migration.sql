CREATE TABLE "core_release_sources" (
  "engine" TEXT PRIMARY KEY, "repository" TEXT NOT NULL DEFAULT 'apernet/hysteria',
  "enabled" BOOLEAN NOT NULL DEFAULT false, "prereleases" BOOLEAN NOT NULL DEFAULT false,
  "auto_publish" BOOLEAN NOT NULL DEFAULT false, "interval_hours" INTEGER NOT NULL DEFAULT 6,
  "recommended" TEXT, "checked_at" TIMESTAMPTZ(6), "scan_id" TEXT,
  "lease_until" TIMESTAMPTZ(6), "last_error" TEXT
);
CREATE TABLE "catalog_releases" (
  "id" UUID PRIMARY KEY, "engine" TEXT NOT NULL, "label" TEXT NOT NULL,
  "version" TEXT NOT NULL, "origin" TEXT NOT NULL, "source_key" TEXT,
  "revision" INTEGER NOT NULL DEFAULT 1, "tag" TEXT, "repository" TEXT, "published" BOOLEAN NOT NULL DEFAULT false,
  "issue" TEXT, "manifest" JSONB NOT NULL, "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE UNIQUE INDEX "catalog_releases_source_key_key" ON "catalog_releases"("source_key");
CREATE UNIQUE INDEX "catalog_releases_engine_label_key" ON "catalog_releases"("engine","label");
CREATE TABLE "core_release_blobs" ("sha256" TEXT PRIMARY KEY, "bytes" BYTEA NOT NULL);
