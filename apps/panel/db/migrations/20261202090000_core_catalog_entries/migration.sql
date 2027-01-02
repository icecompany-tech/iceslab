CREATE TABLE "core_catalog_entries" (
  "id" UUID PRIMARY KEY,
  "name" VARCHAR(64) NOT NULL,
  "name_key" TEXT NOT NULL,
  "adapter" TEXT NOT NULL,
  "source" TEXT NOT NULL,
  "repository" TEXT,
  "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
  CONSTRAINT "core_catalog_source_valid" CHECK (
    ("source" = 'github' AND "repository" IS NOT NULL) OR
    ("source" = 'custom' AND "repository" IS NULL)
  )
);
CREATE UNIQUE INDEX "core_catalog_entries_name_key_key" ON "core_catalog_entries"("name_key");
