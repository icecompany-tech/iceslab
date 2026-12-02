CREATE TABLE "xray_catalog_policies" (
  "catalog_id" TEXT PRIMARY KEY,
  "repository" TEXT,
  "enabled" BOOLEAN NOT NULL DEFAULT false,
  "prereleases" BOOLEAN NOT NULL DEFAULT false,
  "interval_hours" INTEGER NOT NULL DEFAULT 6,
  "arches" TEXT[] DEFAULT ARRAY['amd64','arm64','armv7']::TEXT[],
  "recommended" TEXT,
  "checked_at" TIMESTAMPTZ(6),
  "last_run" JSONB,
  "last_error" TEXT,
  "scan_id" TEXT,
  "lease_until" TIMESTAMPTZ(6)
);
CREATE TABLE "xray_catalog_versions" (
  "catalog_id" TEXT NOT NULL REFERENCES "xray_catalog_policies"("catalog_id") ON DELETE CASCADE ON UPDATE CASCADE,
  "version" TEXT NOT NULL,
  "origin" TEXT NOT NULL,
  "visibility" TEXT NOT NULL DEFAULT 'auto',
  "tag" TEXT NOT NULL,
  "repository" TEXT,
  "assets" JSONB NOT NULL DEFAULT '[]',
  PRIMARY KEY ("catalog_id", "version")
);
