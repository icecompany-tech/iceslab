import { CORE_ARCHES } from '@iceslab/shared';
import { z } from 'zod';
import type { FastifyRequest } from 'fastify';
import type { Prisma } from '../../generated/prisma/client.js';
import { prisma } from '../../prisma.js';
import { intendedEngines } from '../nodes/node-engines.js';
import { readCoreVersions } from '../nodes/node-core-versions.js';
import { Asset, CatalogError, Digest, ENGINE, MAX_FILE, GitHubRepository, Version, native, published } from './catalog.js';
import { coreInventory } from './inventory.js';

const Input = z.object({
  name: z.string().trim().min(1).max(64).regex(/^[^\p{Cc}\p{Cf}]+$/u),
  adapter: z.literal('xray'),
  source: z.enum(['github', 'custom']),
  repository: GitHubRepository.nullish(),
}).strict().refine(s => (s.source === 'github') === Boolean(s.repository), { path: ['repository'] });
const normalize = (name: string) => name.normalize('NFKC').toLowerCase();
const builtins = coreInventory('en', null);
const reserved = new Set(builtins.flatMap(row => [normalize(row.id), normalize(row.name)]));

export async function requireXrayEntry(id: string, db: Prisma.TransactionClient = prisma) {
  if (id === 'xray') return { id, name: 'Xray', adapter: 'xray', source: 'github', repository: 'XTLS/Xray-core' };
  if (!z.uuid().safeParse(id).success) throw new CatalogError(404, 'CATALOG_NOT_FOUND');
  const row = await db.coreCatalogEntry.findUnique({ where: { id } });
  if (!row || row.adapter !== 'xray') throw new CatalogError(404, 'CATALOG_NOT_FOUND');
  return row;
}

type Entry = { id: string; name: string; adapter: string; source: string; repository: string | null };
function entryDto(entry: Entry, lang: 'ru' | 'en', recommended: string | null, nodeCount: number) {
  const xray = coreInventory(lang, null).find(r => r.id === 'xray')!;
  return {
    ...xray, id: entry.id, name: entry.name, adapter: entry.adapter, source: entry.source,
    versions: recommended ? [recommended] : [], sources: entry.repository ? [entry.repository] : [],
    nodeCount, capabilities: { versions: true, github: entry.source === 'github', upload: entry.source === 'custom' },
  };
}

export async function createCatalogEntry(body: unknown, lang: 'ru' | 'en') {
  const { name, adapter, source, repository } = Input.parse(body);
  const nameKey = normalize(name);
  if (reserved.has(nameKey)) throw new CatalogError(409, 'CATALOG_NAME_EXISTS');
  const [entry] = await prisma.coreCatalogEntry.createManyAndReturn({
    data: [{ name, nameKey, adapter, source, repository: repository ?? null }], skipDuplicates: true,
  });
  if (!entry) throw new CatalogError(409, 'CATALOG_NAME_EXISTS');
  return entryDto(entry, lang, null, 0);
}

export async function catalogInventory(lang: 'ru' | 'en') {
  const [entries, policies, hy, nodes] = await Promise.all([
    prisma.coreCatalogEntry.findMany({ orderBy: [{ createdAt: 'asc' }, { id: 'asc' }] }),
    prisma.xrayCatalogPolicy.findMany({ select: { catalogId: true, recommended: true, repository: true } }),
    prisma.coreReleaseSource.findUnique({ where: { engine: ENGINE }, select: { recommended: true } }),
    prisma.node.findMany({ where: { deletedAt: null }, select: { intendedEngines: true, protocol: true, singboxEngine: true, coreVersions: true } }),
  ]);
  const counts = new Map<string, number>();
  for (const node of nodes) {
    for (const engine of intendedEngines(node)) {
      const pin = engine === 'xray' ? readCoreVersions(node.coreVersions).xray : undefined;
      const key = pin?.includes('@') ? pin.split('@', 1)[0]! : engine;
      counts.set(key, (counts.get(key) ?? 0) + 1);
    }
  }
  const byId = new Map(policies.map(p => [p.catalogId, p]));
  const xray = byId.get('xray');
  const label = hy?.recommended;
  const release = label && !native.releases.some(r => r.version === label) ? await published(label) : null;
  const builtinRows = coreInventory(lang, release ? { label: release.label, repository: release.repository,
    arches: Asset.array().parse(release.manifest).map(a => a.arch) } : null).map(row => ({
      ...row, adapter: row.id, source: 'builtin', nodeCount: counts.get(row.id) ?? 0,
      sources: row.id === 'xray' && xray?.repository ? [xray.repository] : row.sources,
      versions: row.id === 'xray' && xray?.recommended ? [xray.recommended] :
        row.id === 'hysteria' && label ? [label] : row.versions,
      capabilities: { versions: ['xray', 'hysteria'].includes(row.id),
        github: ['xray', 'hysteria'].includes(row.id), upload: row.id === 'hysteria' },
    }));
  return [...builtinRows, ...entries.map(row => {
    const policy = byId.get(row.id);
    return entryDto({ ...row, repository: policy?.repository ?? row.repository }, lang, policy?.recommended ?? null, counts.get(row.id) ?? 0);
  })];
}

const Upload = z.object({
  version: Version, arch: z.enum(CORE_ARCHES), sha256: Digest, visibility: z.enum(['always', 'auto', 'hidden']),
}).strict();

export async function uploadXrayFile(catalogId: string, req: FastifyRequest) {
  if ((await requireXrayEntry(catalogId)).source !== 'custom') throw new CatalogError(409, 'NOT_FILE_SOURCE');
  if (!req.isMultipart()) throw new CatalogError(415, 'EXPECTED_MULTIPART');
  let input: z.infer<typeof Upload> | undefined;
  let bytes: Buffer | undefined;
  for await (const part of req.parts({ limits: { files: 1, fields: 1, parts: 3, fileSize: MAX_FILE, fieldSize: 4096 } })) {
    if (part.type === 'file' && part.fieldname === 'file' && !bytes) bytes = await part.toBuffer();
    else if (part.type === 'field' && part.fieldname === 'metadata' && typeof part.value === 'string' && !input) {
      let json: unknown;
      try { json = JSON.parse(part.value); } catch { throw new CatalogError(400, 'INVALID_METADATA'); }
      input = Upload.parse(json);
    } else throw new CatalogError(400, 'INVALID_UPLOAD');
  }
  if (!input || !bytes?.length) throw new CatalogError(400, 'FILE_REQUIRED');
  const { saveXrayUpload } = await import('./xray-catalog.js');
  return saveXrayUpload(catalogId, input.version, [{ arch: input.arch, sha256: input.sha256, bytes }], input.visibility);
}
