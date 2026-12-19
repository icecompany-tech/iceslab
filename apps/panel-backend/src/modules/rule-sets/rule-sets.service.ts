import { deviceListUses, ruleReference } from './rule-sets.device.js';
import { randomUUID } from 'node:crypto';
import type { GeoSet, Prisma } from '../../generated/prisma/client.js';
import { prisma } from '../../prisma.js';
import { eventBus } from '../../lib/infra/event-bus.js';
import { isUniqueViolationOn } from '../../lib/util/unique-violation.js';
import { geoTagList, parseGeoDat } from '../geo-sets/geo-dat.js';
import { collectGeoUses, usesOf } from '../geo-sets/geo-refs.js';
import { publishGeoVersion, sha256Hex } from '../geo-sets/geo-sets.store.js';
import { compileEntries, RuleSetError, type RuleSetInput } from './rule-sets.entries.js';
import { sourceUrl, readSource } from './rule-sets.source.js';

const managed = { ruleName: { not: null } } as const;
const missing = () => new RuleSetError(404, 'RULE_SET_NOT_FOUND', 'Rule set not found');
const conflict = () => new RuleSetError(409, 'RULE_SET_CONFLICT', 'Rule set changed. Reload the current list.');
async function find(id: string, db: Prisma.TransactionClient = prisma) {
  const row = await db.geoSet.findFirst({ where: { id, ...managed } });
  if (!row) throw missing();
  return row;
}

async function lockReferences(tx: Prisma.TransactionClient, id: string) {
  const rows = await tx.$queryRaw<{ id: string }[]>`SELECT id FROM geo_sets WHERE id = ${id}::uuid AND rule_name IS NOT NULL FOR UPDATE`;
  if (!rows.length) throw missing();
}

async function usage(db: Prisma.TransactionClient = prisma) {
  const [sites, devices] = await Promise.all([collectGeoUses(db), deviceListUses(db)]);
  return { sites, devices };
}
type Usage = Awaited<ReturnType<typeof usage>>;
function owners(row: GeoSet, { sites, devices }: Usage) {
  return [...usesOf(sites, row.name), ...(devices.get(row.name) ?? [])];
}

function dto(row: GeoSet, references: Usage) {
  return {
    id: row.id, name: row.ruleName!, kind: row.kind === 'geoip' ? 'ip' : 'domain',
    source: row.sourceType === 'rule-url' ? 'url' : 'manual',
    entries: row.ruleEntries, count: row.ruleEntries.length, url: row.url, refreshHours: row.refreshHours ?? 24,
    reference: ruleReference(row.kind, row.name),
    uses: owners(row, references), lastCheckedAt: row.checkedAt?.toISOString() ?? null,
    lastError: row.error, revision: row.ruleRevision,
  };
}

export async function listRuleSets() {
  const [rows, sites] = await Promise.all([
    prisma.geoSet.findMany({ where: managed, orderBy: [{ ruleName: 'asc' }, { id: 'asc' }] }), usage(),
  ]);
  return rows.map(row => dto(row, sites));
}
export async function getRuleSet(id: string) {
  const [row, sites] = await Promise.all([find(id), usage()]);
  return dto(row, sites);
}

function refuseInUse(row: GeoSet, references: Usage) {
  const uses = owners(row, references);
  if (uses.length) throw new RuleSetError(409, 'RULE_SET_IN_USE', 'Rules still reference this list', { uses });
}

async function pruneVersions(tx: Prisma.TransactionClient, setId: string, keep?: string) {
  // A push already building its file bundle may still be reading the previous hash.
  const where = {
    geoSetId: setId,
    ...(keep ? { id: { not: keep }, fetchedAt: { lt: new Date(Date.now() - 24 * 3600000) } } : {}),
  };
  const old = await tx.geoSetVersion.findMany({ where, select: { sha256: true } });
  if (!old.length) return;
  await tx.geoSetVersion.deleteMany({ where });
  await tx.geoBlob.deleteMany({ where: { sha256: { in: old.map(v => v.sha256) }, versions: { none: {} } } });
}

async function save(input: RuleSetInput, previous?: GeoSet, downloaded?: string[]) {
  const geoKind = input.kind === 'ip' ? 'geoip' : 'geosite';
  const isUrl = input.source === 'url';
  let url: string | null = null;
  if (isUrl && previous && !input.url) throw new RuleSetError(400, 'RULE_SET_INVALID', 'Expected a public HTTPS list URL', { field: 'url' });
  if (isUrl && input.url) {
    try { url = sourceUrl(input.url); }
    catch { throw new RuleSetError(400, 'RULE_SET_INVALID', 'Expected a public HTTPS list URL', { field: 'url' }); }
  }
  const raw = isUrl ? downloaded ?? (previous?.kind === geoKind ? previous.ruleEntries : []) : input.entries;
  const { bytes, entries } = compileEntries(input.kind, raw);
  const sha = sha256Hex(bytes);
  const now = new Date();
  const sourceChanged = previous?.url !== url || previous.sourceType !== 'rule-' + input.source || previous.kind !== geoKind;
  const data = {
    ruleName: input.name, kind: geoKind, sourceType: 'rule-' + input.source, ruleEntries: entries,
    url, refreshHours: input.refreshHours,
  };
  const result = await prisma.$transaction(async tx => {
    if (previous && previous.kind !== geoKind) await lockReferences(tx, previous.id);
    const references = await usage(tx);
    let row;
    if (previous) {
      if (previous.kind !== geoKind) refuseInUse(previous, references);
      const expected = input.expectedRevision ?? previous.ruleRevision;
      if (expected !== previous.ruleRevision) throw conflict();
      const update = await tx.geoSet.updateMany({ where: { id: previous.id, ruleRevision: expected }, data: { ...data, ruleRevision: { increment: 1 } } });
      if (!update.count) throw conflict();
      row = await find(previous.id, tx);
    } else {
      row = await tx.geoSet.create({ data: { ...data, name: 'rs-' + randomUUID().replaceAll('-', '').slice(0, 26), ruleRevision: 1 } });
    }

    const priorId = row.currentVersionId;
    await tx.geoBlob.createMany({ data: [{ sha256: sha, data: Buffer.from(bytes), sizeBytes: bytes.length }], skipDuplicates: true });
    const versionId = await publishGeoVersion(tx, row.id, {
      version: sha.slice(0, 12), sha256: sha, sourceSha256: sha, sizeBytes: bytes.length, now, tags: geoTagList(parseGeoDat(bytes, geoKind)),
      format: 'dat', etag: null, lastModified: null,
    });
    await pruneVersions(tx, row.id, versionId);
    // The source's attempt timestamp is independent of editing its name or interval.
    const final = await tx.geoSet.update({ where: { id: row.id }, data: {
      checkedAt: downloaded ? now : sourceChanged ? null : previous?.checkedAt ?? null,
      error: downloaded || sourceChanged ? null : previous?.error,
      status: !downloaded && !sourceChanged && previous?.error ? 'broken' : 'verified',
    } });
    const nodeIds = priorId === versionId ? [] : [...new Set(references.sites.filter(s => s.ref.set === row.name).flatMap(s => s.nodeIds))];
    return { value: dto(final, references), nodeIds };
  }).catch((err: unknown) => {
    if (isUniqueViolationOn(err, 'geo_sets_rule_name_key', ['rule_name'])) throw new RuleSetError(409, 'RULE_SET_NAME_TAKEN', 'Rule set name already exists', { field: 'name' });
    throw err;
  });
  if (result.nodeIds.length) eventBus.emit('geo.rolledOut', { geoSetId: result.value.id, nodeIds: result.nodeIds });
  return result.value;
}

export const createRuleSet = (input: RuleSetInput) => save(input);
export const updateRuleSet = async (id: string, input: RuleSetInput) => save(input, await find(id));

export async function refreshRuleSet(id: string) {
  const before = await find(id);
  if (before.sourceType !== 'rule-url' || !before.url) throw new RuleSetError(400, 'RULE_SET_INVALID', 'Save the HTTPS list URL first', { field: 'url' });
  const kind = before.kind === 'geoip' ? 'ip' : 'domain';
  let downloaded: string[];
  try {
    downloaded = await readSource(before.url);
    compileEntries(kind, downloaded);
  } catch (err) {
    // Source errors are public status; exclude URL query strings and source content.
    const msg = err instanceof RuleSetError || (err instanceof Error && /^List source returned HTTP \d+$/.test(err.message))
      ? err.message : 'Could not read list source';
    const update = await prisma.geoSet.updateMany({ where: { id, ruleRevision: before.ruleRevision }, data: {
      status: 'broken', checkedAt: new Date(), error: msg, ruleRevision: { increment: 1 },
    } });
    if (!update.count) throw conflict();
    throw new RuleSetError(502, 'RULE_SET_SOURCE_FAILED', msg);
  }
  return save({ name: before.ruleName!, kind, source: 'url', url: before.url, refreshHours: before.refreshHours ?? 24, entries: [] }, before, downloaded);
}

export async function deleteRuleSet(id: string) {
  await prisma.$transaction(async tx => {
    await lockReferences(tx, id);
    const row = await find(id, tx);
    refuseInUse(row, await usage(tx));
    const cleared = await tx.geoSet.updateMany({ where: { id, ruleRevision: row.ruleRevision }, data: { currentVersionId: null } });
    if (!cleared.count) throw conflict();
    await pruneVersions(tx, id);
    await tx.geoSet.delete({ where: { id } });
  });
}
