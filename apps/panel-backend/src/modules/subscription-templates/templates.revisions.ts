import type { TemplateType } from '@iceslab/shared';
import type { Prisma, SubscriptionTemplate, SubscriptionTemplateRevision } from '../../generated/prisma/client.js';
import { prisma } from '../../prisma.js';
import { DEFAULT_TEMPLATE_BODIES, DEFAULT_TEMPLATE_NAME, DEFAULT_TEMPLATES_REVISION, defaultTypeOf } from '@iceslab/shared/templates.defaults';

export type TemplateRevisionActor = { type: 'admin' | 'apiToken'; name: string };
type Revision = SubscriptionTemplateRevision;
type Document = Pick<Revision, 'name' | 'body' | 'isBuiltIn'>;
type Kind = 'created' | 'updated' | 'restored' | 'default_restored';

export type TemplateRevisionHead = Document & Pick<Revision, 'templateId' | 'revision'>;

export function revisionNumber(head: TemplateRevisionHead | null | undefined, current: Document): number {
  if (!head) return 1;
  const changed = head.isBuiltIn !== current.isBuiltIn || head.name !== current.name || head.body !== current.body;
  return head.revision + Number(changed);
}

export class TemplateRevisionError extends Error {
  constructor(
    public readonly code: 'TEMPLATE_REVISION_CONFLICT' | 'TEMPLATE_REVISION_NOT_FOUND',
    public readonly currentRevision?: number,
  ) {
    super(code);
  }
}

export async function lockTemplate(tx: Prisma.TransactionClient, id: string): Promise<void> {
  // A Default has no row to lock before its first edit or after a reset.
  await tx.$executeRaw`SELECT pg_advisory_xact_lock(hashtextextended(${'subscription-template:' + id}, 0))`;
}

export function rowDocument(row: SubscriptionTemplate): Document {
  return { name: row.name, body: row.body, isBuiltIn: false };
}

export function builtinDocument(type: TemplateType): Document {
  return { name: DEFAULT_TEMPLATE_NAME, body: DEFAULT_TEMPLATE_BODIES[type], isBuiltIn: true };
}

export async function loadTemplateState(tx: Prisma.TransactionClient, id: string) {
  const defaultType = defaultTypeOf(id);
  const row = await tx.subscriptionTemplate.findUnique({ where: { id } });
  const type = defaultType ?? (row?.type as TemplateType | undefined);
  if (!type) return null;
  const stored = await tx.subscriptionTemplateRevision.findFirst({
    where: { templateId: id }, orderBy: { revision: 'desc' },
  });
  const document = row ? rowDocument(row) : builtinDocument(type);
  // Before the first edit a code Default has a virtual baseline. If the code
  // changes while it is active, that change has its own revision.
  const revision = revisionNumber(stored, document);
  const pending: Revision | null = revision !== stored?.revision
    ? {
        templateId: id, revision,
        createdAt: row?.updatedAt ?? new Date(DEFAULT_TEMPLATES_REVISION),
        kind: !stored ? 'baseline' : document.isBuiltIn ? 'builtin_updated' : 'updated',
        actorType: null, actorName: null, restoredFrom: null, ...document,
      }
    : null;
  return { type, defaultType, row, current: (pending ?? stored)!, pending };
}

export type TemplateState = NonNullable<Awaited<ReturnType<typeof loadTemplateState>>>;

export function expectCurrentRevision(current: Revision, expected: number | undefined): void {
  if (expected !== undefined && current.revision !== expected) {
    throw new TemplateRevisionError('TEMPLATE_REVISION_CONFLICT', current.revision);
  }
}

export async function templateRevisionAt(tx: Prisma.TransactionClient, current: Revision, revision: number) {
  if (current.revision === revision) return current;
  const target = await tx.subscriptionTemplateRevision.findUnique({
    where: { templateId_revision: { templateId: current.templateId, revision } },
  });
  if (!target) throw new TemplateRevisionError('TEMPLATE_REVISION_NOT_FOUND', current.revision);
  return target;
}

export async function appendTemplateRevision(
  tx: Prisma.TransactionClient,
  id: string,
  state: TemplateState | null,
  document: Document,
  kind: Kind,
  actor?: TemplateRevisionActor,
  restoredFrom?: number,
) {
  if (state?.pending) await tx.subscriptionTemplateRevision.create({ data: state.pending });
  const revision = (state?.current.revision ?? 0) + 1;
  await tx.subscriptionTemplateRevision.create({
    data: { templateId: id, revision, kind, actorType: actor?.type, actorName: actor?.name, restoredFrom, ...document },
  });
  return revision;
}

const PAGE_SIZE = 30;

export function listTemplateRevisions(id: string, before?: number) {
  return prisma.$transaction(async (tx) => {
    const state = await loadTemplateState(tx, id);
    if (!state) throw new TemplateRevisionError('TEMPLATE_REVISION_NOT_FOUND');
    const rows = await tx.subscriptionTemplateRevision.findMany({
      where: { templateId: id, revision: before === undefined ? undefined : { lt: before } },
      orderBy: { revision: 'desc' }, take: PAGE_SIZE + 1,
    });
    if (state.pending && (before === undefined || state.pending.revision < before)) rows.unshift(state.pending);
    return {
      currentRevision: state.current.revision,
      revisions: rows.slice(0, PAGE_SIZE).map((row) => ({
        revision: row.revision, createdAt: row.createdAt.toISOString(), kind: row.kind,
        actor: row.actorType && row.actorName ? { type: row.actorType, name: row.actorName } : null,
        restoredFrom: row.restoredFrom, isBuiltIn: row.isBuiltIn,
      })),
      nextBefore: rows.length > PAGE_SIZE ? rows[PAGE_SIZE - 1]!.revision : null,
    };
  }, { isolationLevel: 'RepeatableRead' });
}

function revisionDocument({ name, body, isBuiltIn }: Revision): Document {
  return { name, body, isBuiltIn };
}

export function diffTemplateRevision(id: string, revision: number) {
  return prisma.$transaction(async (tx) => {
    const state = await loadTemplateState(tx, id);
    if (!state) throw new TemplateRevisionError('TEMPLATE_REVISION_NOT_FOUND');
    const target = await templateRevisionAt(tx, state.current, revision);
    return {
      currentRevision: state.current.revision, targetRevision: target.revision,
      before: revisionDocument(state.current), after: revisionDocument(target),
    };
  }, { isolationLevel: 'RepeatableRead' });
}
