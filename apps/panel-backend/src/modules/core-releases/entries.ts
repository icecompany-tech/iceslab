import { recipeEngine, recipeSelection } from './install-recipes.js';
import { CORE_ARCHES } from '@iceslab/shared';
import { z } from 'zod';
import type { Prisma } from '../../generated/prisma/client.js';
import { prisma } from '../../prisma.js';
import { intendedEngines } from '../nodes/node-engines.js';
import { readCoreVersions } from '../nodes/node-core-versions.js';
import { Asset, CatalogError, Digest, ENGINE, GitHubRepository, Version, native, published } from './catalog.js';
import { coreInventory } from './inventory.js';
import { adapterSchema, isManagedAdapter, managedComponent, primarySources, type ManagedAdapter } from './managed-adapters.js';

const Input = z.object({
  name: z.string().trim().min(1).max(64).regex(/^[^\p{Cc}\p{Cf}]+$/u),
  adapter: adapterSchema,
  source: z.enum(['github', 'custom']),
  repository: GitHubRepository.nullish(),
}).strict().refine(s => (s.source === 'github') === Boolean(s.repository), { path: ['repository'] });
const normalize = (name: string) => name.normalize('NFKC').toLowerCase();
const builtins = coreInventory('en', null);
const reserved = new Set(builtins.flatMap(row => [normalize(row.id), normalize(row.name)]));

export async function requireManagedEntry(id: string, db: Prisma.TransactionClient = prisma, expected?: ManagedAdapter) {
  if (isManagedAdapter(id)) {
    if (expected && expected !== id) throw new CatalogError(404, 'CATALOG_NOT_FOUND');
    return { id, ...primarySources[id], adapter: id, source: 'github' };
  }
  if (!z.uuid().safeParse(id).success) throw new CatalogError(404, 'CATALOG_NOT_FOUND');
  const row = await db.coreCatalogEntry.findUnique({ where: { id } });
  if (!row || !isManagedAdapter(row.adapter) || (expected && expected !== row.adapter))
    throw new CatalogError(404, 'CATALOG_NOT_FOUND');
  return { ...row, adapter: row.adapter };
}

type Entry = { id: string; name: string; adapter: string; source: string; repository: string | null };
function entryDto(entry: Entry, lang: 'ru' | 'en', recommended: string | null, nodeCount: number) {
  const base = coreInventory(lang, null).find(r => r.id === entry.adapter)!;
  return {
    ...base, id: entry.id, name: entry.name, adapter: entry.adapter, source: entry.source,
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
    prisma.node.findMany({ where: { deletedAt: null }, select: { intendedEngines: true, protocol: true, singboxEngine: true, coreVersions: true, coreRecipes: true } }),
  ]);
  const counts = new Map<string, number>();
  for (const node of nodes) {
    if (recipeSelection(node.coreRecipes, 'tproxy-server').recipe)
      counts.set('tproxy-server', (counts.get('tproxy-server') ?? 0) + 1);
    for (const engine of intendedEngines(node)) {
      const pin = isManagedAdapter(engine) ? readCoreVersions(node.coreVersions)[managedComponent(engine)] : undefined;
      const key = pin?.includes('@') ? pin.split('@', 1)[0]! : engine;
      counts.set(key, (counts.get(key) ?? 0) + 1);
    }
  }
  const byId = new Map(policies.map(p => [p.catalogId, p]));
  const label = hy?.recommended;
  const release = label && !native.releases.some(r => r.version === label) ? await published(label) : null;
  const hysteria = release ? {
    label: release.label,
    repository: release.repository,
    arches: Asset.array().parse(release.manifest).map(a => a.arch),
  } : null;
  const builtinRows = coreInventory(lang, hysteria).map(row => {
    const managed = isManagedAdapter(row.id);
    const policy = managed ? byId.get(row.id) : undefined;
    const recommended = row.id === 'hysteria' ? label : policy?.recommended;
    const versions = managed || row.id === 'hysteria';
    return {
      ...row, adapter: row.id, source: 'builtin', nodeCount: counts.get(row.id) ?? 0,
      sources: policy?.repository ? [policy.repository] : row.sources,
      versions: recommended ? [recommended] : row.versions,
      capabilities: { versions, github: versions, upload: row.id === 'hysteria',
        ...(recipeEngine.safeParse(row.id).success ? { recipe: true } : {}) },
    };
  });
  return [...builtinRows, ...entries.map(row => {
    const policy = byId.get(row.id);
    return entryDto({ ...row, repository: policy?.repository ?? row.repository }, lang, policy?.recommended ?? null, counts.get(row.id) ?? 0);
  })];
}

export const managedLinkInput = z.object({
  version: Version, arch: z.enum(CORE_ARCHES), url: z.string().max(2048), sha256: Digest, visibility: z.enum(['always', 'auto', 'hidden']),
}).strict();
