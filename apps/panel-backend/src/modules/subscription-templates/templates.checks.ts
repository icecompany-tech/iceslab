import { createHash } from 'node:crypto';
import type { TemplateType } from '@iceslab/shared';
import type { Prisma } from '../../generated/prisma/client.js';
import { prisma } from '../../prisma.js';
import { DEFAULT_TEMPLATE_BODIES } from '@iceslab/shared/templates.defaults';

const RECENT_NONCURRENT_PER_TYPE = 64;

function bodyHash(body: string): string {
  return createHash('sha256').update(body, 'utf8').digest('hex');
}

export type TemplateCheck = { ok: boolean | null };

export async function templateChecks(tx: Prisma.TransactionClient) {
  const rows = await tx.subscriptionTemplateCheck.findMany({
    select: { type: true, bodyHash: true, ok: true },
  });
  const checks = new Map(rows.map((row) => [row.type + ':' + row.bodyHash, { ok: row.ok }]));
  return (type: TemplateType, body: string): TemplateCheck | null =>
    checks.get(type + ':' + bodyHash(body)) ?? null;
}

export async function recordTemplateCheck(type: TemplateType, body: string, ok: boolean | null): Promise<void> {
  const hash = bodyHash(body);
  const builtinHash = bodyHash(DEFAULT_TEMPLATE_BODIES[type]);
  const checkedAt = new Date();
  await prisma.$transaction(async (tx) => {
    // Keep competing upserts and pruning in one order for this type.
    await tx.$executeRaw`SELECT pg_advisory_xact_lock(hashtextextended(${'subscription-template-check:' + type}, 0))`;
    await tx.$executeRaw`
      INSERT INTO subscription_template_checks (type, body_hash, ok, checked_at)
      VALUES (${type}, ${hash}, ${ok}, ${checkedAt})
      ON CONFLICT (type, body_hash) DO UPDATE
      SET ok = EXCLUDED.ok, checked_at = EXCLUDED.checked_at
      WHERE subscription_template_checks.checked_at <= EXCLUDED.checked_at
    `;
    // Preserve active bodies and the code Default. Others compete for the
    // fixed budget, including drafts that were never saved and old revisions.
    await tx.$executeRaw`
      WITH active_hashes AS MATERIALIZED (
        SELECT encode(sha256(convert_to(body, 'UTF8')), 'hex') AS hash
        FROM subscription_templates WHERE type = ${type}
      ), expired AS (
        SELECT c.body_hash
        FROM subscription_template_checks c
        WHERE c.type = ${type} AND c.body_hash <> ${builtinHash}
          AND NOT EXISTS (SELECT 1 FROM active_hashes a WHERE a.hash = c.body_hash)
        ORDER BY c.checked_at DESC, c.body_hash
        OFFSET ${RECENT_NONCURRENT_PER_TYPE}
      )
      DELETE FROM subscription_template_checks c
      USING expired e
      WHERE c.type = ${type} AND c.body_hash = e.body_hash
    `;
  });
}
