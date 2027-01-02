CREATE TABLE "subscription_template_checks" (
    "type" VARCHAR(32) NOT NULL,
    "body_hash" VARCHAR(64) NOT NULL,
    "ok" BOOLEAN,
    "checked_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT "subscription_template_checks_pkey" PRIMARY KEY ("type", "body_hash")
);

CREATE INDEX "subscription_template_checks_type_checked_at_idx"
    ON "subscription_template_checks"("type", "checked_at" DESC);
