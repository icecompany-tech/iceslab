ALTER TABLE "api_tokens"
  ADD COLUMN "operations" JSONB,
  ADD COLUMN "revision" INTEGER NOT NULL DEFAULT 1,
  ADD CONSTRAINT "api_tokens_operations_array" CHECK ("operations" IS NULL OR jsonb_typeof("operations") = 'array');
