import { TEMPLATE_TYPES, type TemplateType } from '@iceslab/shared';
import { Prisma } from '../../generated/prisma/client.js';
import { prisma } from '../../prisma.js';
import {
  DEFAULT_TEMPLATE_BODIES,
  DEFAULT_TEMPLATE_IDS,
  DEFAULT_TEMPLATE_NAME,
  DEFAULT_TEMPLATES_REVISION,
  defaultTypeOf,
  isReservedName,
} from '@iceslab/shared/templates.defaults';
import { checkTemplateBody, TEMPLATE_BODY_MAX, TemplateInvalidError } from './templates.parse.js';
import { templateChecks, type TemplateCheck } from './templates.checks.js';
import { readFrame, type Frame } from '../subscription/subscription.frames.js';
import {
  appendTemplateRevision, builtinDocument, expectCurrentRevision, loadTemplateState, lockTemplate, rowDocument,
  revisionNumber, templateRevisionAt, type TemplateRevisionActor, type TemplateRevisionHead, type TemplateState,
} from './templates.revisions.js';

/**
 * A-236 step 2: subscription templates, the API contract 4.5a
 * (docs/plan/subscription-templates.md). The Default of each type is code
 * (templates.defaults.ts) until the operator edits it.
 */

export interface PublicTemplate {
  id: string;
  type: TemplateType;
  name: string;
  body: string;
  isDefault: boolean;
  updatedAt: string;
}

export class TemplateNotFoundError extends Error {
  readonly code = 'NOT_FOUND';
  constructor(what: string) {
    super(`Template ${what} not found`);
    this.name = 'TemplateNotFoundError';
  }
}

export class TemplateNameTakenError extends Error {
  readonly code = 'TEMPLATE_NAME_TAKEN';
  constructor(type: string, name: string) {
    super(
      isReservedName(name)
        ? `"${DEFAULT_TEMPLATE_NAME}" is the built-in template of every type: edit it, or pick another name`
        : `a ${type} template named "${name}" already exists`,
    );
    this.name = 'TemplateNameTakenError';
  }
}

export class TemplateDefaultProtectedError extends Error {
  readonly code = 'TEMPLATE_DEFAULT_PROTECTED';
  constructor(what: string) {
    super(`the ${DEFAULT_TEMPLATE_NAME} template ${what}: restore it to the built-in body instead`);
    this.name = 'TemplateDefaultProtectedError';
  }
}

export class TemplateNotDefaultError extends Error {
  readonly code = 'TEMPLATE_NOT_DEFAULT';
  constructor() {
    super(`only a ${DEFAULT_TEMPLATE_NAME} template has a built-in body to restore`);
    this.name = 'TemplateNotDefaultError';
  }
}

type EditableTemplate = PublicTemplate & { currentRevision: number };

type Row = { id: string; type: string; name: string; body: string; updatedAt: Date };

function toDto(r: Row): PublicTemplate {
  return {
    id: r.id,
    type: r.type as TemplateType,
    name: r.name,
    body: r.body,
    isDefault: r.name === DEFAULT_TEMPLATE_NAME,
    updatedAt: r.updatedAt.toISOString(),
  };
}

function codeDefault(type: TemplateType): PublicTemplate {
  return {
    id: DEFAULT_TEMPLATE_IDS[type],
    type,
    name: DEFAULT_TEMPLATE_NAME,
    body: DEFAULT_TEMPLATE_BODIES[type],
    isDefault: true,
    updatedAt: DEFAULT_TEMPLATES_REVISION,
  };
}

// ---------------------------------------------------------------- cache

/**
 * In-process cache of the whole table, as the SRR rules are kept: the
 * subscription reads a template on every request, the operator writes one a
 * day. Dropped on every write here; a write through another process (a raw
 * SQL edit) is seen when the entry ages out.
 * With several panel processes a write in one reaches the others only when
 * their entry ages out, up to the TTL; after the api/worker/sub split (E4) the
 * drop goes over a shared channel.
 */
const CACHE_TTL_MS = 60_000;
let cache: { at: number; rows: Row[] } | null = null;
let cacheVersion = 0;

export function invalidateTemplateCache(): void {
  cacheVersion++;
  cache = null;
}

async function rows(): Promise<Row[]> {
  if (cache && Date.now() - cache.at < CACHE_TTL_MS) return cache.rows;
  const version = cacheVersion;
  const all = await prisma.subscriptionTemplate.findMany({
    select: { id: true, type: true, name: true, body: true, updatedAt: true },
    orderBy: [{ type: 'asc' }, { name: 'asc' }],
  });
  if (version === cacheVersion) cache = { at: Date.now(), rows: all };
  return all;
}

// ---------------------------------------------------------------- reading

/** Read the editor's body and revision in the same database snapshot. The
 * public delivery cache is independent of this list. */
export async function listTemplates(): Promise<(EditableTemplate & { isBuiltIn: boolean; lastCheck: TemplateCheck | null })[]> {
  return prisma.$transaction(async (tx) => {
    const all = await tx.subscriptionTemplate.findMany({
      select: { id: true, type: true, name: true, body: true, updatedAt: true },
      orderBy: [{ type: 'asc' }, { name: 'asc' }],
    });
    const latest = await tx.$queryRaw<TemplateRevisionHead[]>`
      SELECT DISTINCT ON (template_id) template_id AS "templateId",
             revision, name, body, is_built_in AS "isBuiltIn"
      FROM subscription_template_revisions
      ORDER BY template_id, revision DESC
    `;
    const heads = new Map(latest.map((row) => [row.templateId, row]));
    const lastCheck = await templateChecks(tx);
    const withRevision = (template: PublicTemplate, isBuiltIn: boolean) => ({
      ...template,
      isBuiltIn,
      currentRevision: revisionNumber(heads.get(template.id), { ...template, isBuiltIn }),
      lastCheck: lastCheck(template.type, template.body),
    });
    return TEMPLATE_TYPES.flatMap((type) => {
      const mine = all.filter((row) => row.type === type);
      const edited = mine.find((row) => row.name === DEFAULT_TEMPLATE_NAME);
      return [
        edited ? withRevision(toDto(edited), false) : withRevision(codeDefault(type), true),
        ...mine.filter((row) => row.name !== DEFAULT_TEMPLATE_NAME).map((row) => withRevision(toDto(row), false)),
      ];
    });
  }, { isolationLevel: 'RepeatableRead' });
}

/** The template of `type` named `name` (Default: the edited one or the code),
 *  or null. What the subscription asks for `?template=`. */
export async function readSampleSource(id: string) {
  const state = await prisma.$transaction(tx => loadTemplateState(tx, id), { isolationLevel: 'RepeatableRead' });
  if (!state) throw new TemplateNotFoundError(id);
  return { type: state.type, body: state.current.body, revision: state.current.revision };
}

export async function findTemplate(type: TemplateType, name: string): Promise<PublicTemplate | null> {
  const all = await rows();
  const row = all.find((r) => r.type === type && r.name === name);
  if (row) return toDto(row);
  return name === DEFAULT_TEMPLATE_NAME ? codeDefault(type) : null;
}

/**
 * The frame a subscription is built with: the template of `type` named
 * `name`, read. `frame` is absent for the code Default, so the builders take
 * their own Default (and the bundles that only the Default knows); `found`
 * is false for a name the type does not have.
 */
export async function frameFor(type: TemplateType, name: string): Promise<{ found: boolean; frame?: Frame }> {
  const all = await rows();
  const row = all.find((r) => r.type === type && r.name === name);
  if (row) return { found: true, frame: readFrame(type, row.body) };
  return { found: name === DEFAULT_TEMPLATE_NAME };
}

/** The template type a format is framed by: the shared rule (A-249), kept
 *  importable from here for the callers that read it with the service. */
export { templateTypeForFormat } from '@iceslab/shared';

// ---------------------------------------------------------------- writing

function isUniqueViolation(err: unknown): boolean {
  return err instanceof Prisma.PrismaClientKnownRequestError && err.code === 'P2002';
}

type TemplateEdit = { name?: string; body?: string; expectedCurrentRevision?: number };

async function lockState(tx: Prisma.TransactionClient, id: string): Promise<TemplateState> {
  await lockTemplate(tx, id);
  const state = await loadTemplateState(tx, id);
  if (!state) throw new TemplateNotFoundError(id);
  return state;
}

async function writeActive(
  tx: Prisma.TransactionClient,
  id: string,
  state: TemplateState,
  document: { name: string; body: string; isBuiltIn: boolean },
): Promise<PublicTemplate> {
  if (document.isBuiltIn) {
    await tx.subscriptionTemplate.deleteMany({ where: { id } });
    return codeDefault(state.type);
  }
  const { name, body } = document;
  try {
    const row = state.row
      ? await tx.subscriptionTemplate.update({ where: { id }, data: { name, body } })
      : await tx.subscriptionTemplate.create({ data: { id, type: state.type, name, body } });
    return toDto(row);
  } catch (err) {
    if (isUniqueViolation(err)) throw new TemplateNameTakenError(state.type, name);
    throw err;
  }
}

export async function createTemplate(
  input: { type: TemplateType; name: string; body: string },
  actor?: TemplateRevisionActor,
): Promise<EditableTemplate> {
  const name = input.name.trim();
  if (isReservedName(name)) throw new TemplateNameTakenError(input.type, name);
  checkTemplateBody(input.type, input.body);
  try {
    const result = await prisma.$transaction(async (tx) => {
      const row = await tx.subscriptionTemplate.create({ data: { type: input.type, name, body: input.body } });
      const currentRevision = await appendTemplateRevision(tx, row.id, null, rowDocument(row), 'created', actor);
      return { ...toDto(row), currentRevision };
    });
    invalidateTemplateCache();
    return result;
  } catch (err) {
    if (isUniqueViolation(err)) throw new TemplateNameTakenError(input.type, name);
    throw err;
  }
}

/** Keep both partial edits and the virtual Default supported for existing callers. */
export async function updateTemplate(id: string, input: TemplateEdit, actor?: TemplateRevisionActor): Promise<EditableTemplate> {
  const result = await prisma.$transaction(async (tx) => {
    const state = await lockState(tx, id);
    expectCurrentRevision(state.current, input.expectedCurrentRevision);
    const name = input.name?.trim();
    if (state.defaultType) {
      if (name !== undefined && name !== DEFAULT_TEMPLATE_NAME) throw new TemplateDefaultProtectedError('keeps its name');
      if (input.body === undefined) {
        const template = state.row ? toDto(state.row) : codeDefault(state.type);
        return { ...template, currentRevision: state.current.revision };
      }
    } else {
      if (name !== undefined && isReservedName(name)) throw new TemplateNameTakenError(state.type, name);
      if (name === undefined && input.body === undefined) {
        return { ...toDto(state.row!), currentRevision: state.current.revision };
      }
    }
    if (input.body !== undefined) checkTemplateBody(state.type, input.body);
    const document = {
      name: name ?? state.current.name, body: input.body ?? state.current.body, isBuiltIn: false,
    };
    const template = await writeActive(tx, id, state, document);
    const currentRevision = await appendTemplateRevision(tx, id, state, document, 'updated', actor);
    return { ...template, currentRevision };
  });
  invalidateTemplateCache();
  return result;
}

export async function deleteTemplate(id: string): Promise<void> {
  if (defaultTypeOf(id)) throw new TemplateDefaultProtectedError('is not deleted');
  await prisma.$transaction(async (tx) => {
    await lockState(tx, id);
    await tx.subscriptionTemplate.delete({ where: { id } });
    await tx.subscriptionTemplateRevision.deleteMany({ where: { templateId: id } });
  });
  invalidateTemplateCache();
}

/** A Default reset deliberately uses the code's native rendering path. */
export async function restoreDefault(id: string, expectedCurrentRevision?: number, actor?: TemplateRevisionActor): Promise<EditableTemplate> {
  const result = await prisma.$transaction(async (tx) => {
    const state = await lockState(tx, id);
    if (!state.defaultType) throw new TemplateNotDefaultError();
    expectCurrentRevision(state.current, expectedCurrentRevision);
    if (!state.row) return { ...codeDefault(state.type), currentRevision: state.current.revision };
    const document = builtinDocument(state.type);
    const template = await writeActive(tx, id, state, document);
    const currentRevision = await appendTemplateRevision(tx, id, state, document, 'default_restored', actor);
    return { ...template, currentRevision };
  });
  invalidateTemplateCache();
  return result;
}

export async function restoreTemplateRevision(id: string, revision: number, expectedCurrentRevision: number, actor?: TemplateRevisionActor) {
  const result = await prisma.$transaction(async (tx) => {
    const state = await lockState(tx, id);
    expectCurrentRevision(state.current, expectedCurrentRevision);
    const target = await templateRevisionAt(tx, state.current, revision);
    if (target.body.length > TEMPLATE_BODY_MAX) throw new TemplateInvalidError('the stored template is larger than 256 KiB');
    if (state.defaultType && target.name !== DEFAULT_TEMPLATE_NAME) throw new TemplateDefaultProtectedError('keeps its name');
    if (!state.defaultType && isReservedName(target.name)) throw new TemplateNameTakenError(state.type, target.name);
    try {
      checkTemplateBody(state.type, target.body);
    } catch (err) {
      if (!(err instanceof TemplateInvalidError)) throw err;
      throw new TemplateInvalidError('the stored template does not pass current validation', err.line, err.column);
    }
    const document = {
      name: target.name, body: target.body,
      // An older code Default is an explicit frame once the build's body changes.
      isBuiltIn: Boolean(state.defaultType && target.isBuiltIn && target.body === DEFAULT_TEMPLATE_BODIES[state.type]),
    };
    const template = await writeActive(tx, id, state, document);
    const currentRevision = await appendTemplateRevision(tx, id, state, document, 'restored', actor, target.revision);
    return { template, currentRevision };
  });
  invalidateTemplateCache();
  return result;
}
