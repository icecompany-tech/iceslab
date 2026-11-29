BEGIN;

-- The same identity also represents a code Default when its override row is absent.
CREATE TABLE "subscription_template_revisions" (
    "template_id" UUID NOT NULL,
    "revision" INTEGER NOT NULL,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "kind" VARCHAR(16) NOT NULL,
    "actor_type" VARCHAR(16),
    "actor_name" VARCHAR(128),
    "restored_from" INTEGER,
    "name" VARCHAR(64) NOT NULL,
    "body" TEXT NOT NULL,
    "is_built_in" BOOLEAN NOT NULL,
    CONSTRAINT "subscription_template_revisions_pkey" PRIMARY KEY ("template_id", "revision")
);

INSERT INTO "subscription_template_revisions"
    ("template_id", "revision", "created_at", "kind", "name", "body", "is_built_in")
SELECT "id", 1, "updated_at", 'baseline', "name", "body", false
FROM "subscription_templates";

COMMIT;
