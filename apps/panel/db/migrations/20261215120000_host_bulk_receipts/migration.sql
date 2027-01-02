-- Durable idempotency receipts for transactional bulk host creation.
CREATE TABLE "host_bulk_receipts" (
    "actor_key" VARCHAR(128) NOT NULL,
    "request_key" VARCHAR(128) NOT NULL,
    "digest" CHAR(64) NOT NULL,
    "result" JSONB NOT NULL,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "host_bulk_receipts_pkey" PRIMARY KEY ("actor_key", "request_key")
);
