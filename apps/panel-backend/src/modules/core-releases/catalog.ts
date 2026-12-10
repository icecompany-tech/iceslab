import { CORE_ARCHES, CORE_VERSIONS, coreReleaseOf, judgeCoreVersion, type CoreArch, type NodeCoreVersions, resolveCoreVersions } from '@iceslab/shared';
import { z } from 'zod';
import { adapterSchema, managedComponent, type ManagedAdapter } from './managed-adapters.js';
import { CatalogError } from './catalog-error.js';
import { githubAssetUrl, validateAssetUrl } from './artifact-url.js';
export { CatalogError, ensure } from './catalog-error.js';
import { prisma } from '../../prisma.js';
import type { Prisma } from '../../generated/prisma/client.js';

export const ENGINE = 'hysteria';
export const MAX_FILE = 64 * 1024 * 1024;
export const Label = z.string().regex(/^[0-9A-Za-z][0-9A-Za-z.+_-]{0,63}$/);
export const Version = z.string().regex(/^\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?$/).max(64);
export const Digest = z.string().regex(/^[a-f0-9]{64}$/);
export const Asset = z.object({
  arch: z.enum(CORE_ARCHES), file: z.string().regex(/^[a-zA-Z0-9][a-zA-Z0-9_.+-]{0,127}$/),
  sha256: Digest.nullable(), verified: z.boolean(), url: z.string().optional(),
});
export type AssetMeta = z.infer<typeof Asset>;
const RepositorySlug = z.string().max(165).regex(/^[a-z0-9][a-z0-9-]*\/[a-z0-9][a-z0-9._-]*$/i);
export const GitHubRepository = z.string().trim().max(2048).transform(value => {
  const homepage = /^https:\/\/github\.com\/([^/?#]+\/[^/?#]+)\/?(?:[?#].*)?$/i.exec(value);
  return homepage ? homepage[1]!.replace(/\.git$/i, '') : value;
}).pipe(RepositorySlug);
export const Settings = z.object({
  repository: GitHubRepository,
  enabled: z.boolean(), prereleases: z.boolean(), autoPublish: z.boolean(),
  intervalHours: z.union([z.literal(1), z.literal(6), z.literal(24)]),
});
export const native = CORE_VERSIONS.hysteria;
export function allowed(version: string) {
  const result = judgeCoreVersion(ENGINE, version);
  return version.startsWith('2.') && result.kind !== 'known-bad' && result.kind !== 'above-ceiling';
}
export function source() {
  return prisma.coreReleaseSource.upsert({ where: { engine: ENGINE }, update: {}, create: { engine: ENGINE } });
}
type ReleaseSource = { origin: string; repository: string | null; tag: string | null; manifest: unknown; issue?: string | null };

// Rows registered before direct downloads have only the repository, tag and filename.
// A previously uploaded local file needs an external address from its owner.
export function hysteriaAssets(release: ReleaseSource) {
  return Asset.array().parse(release.manifest).map(asset => {
    let url: string | undefined;
    try {
      if (asset.url) url = validateAssetUrl(asset.url);
      else if (release.origin === 'github' && release.repository && release.tag)
        url = githubAssetUrl(release.repository, release.tag, asset.file);
    } catch (error) {
      if (!(error instanceof CatalogError)) throw error;
    }
    return { ...asset, url, verified: Boolean(url && asset.sha256) };
  });
}

export function hysteriaReleaseReady(release: ReleaseSource) {
  const assets = hysteriaAssets(release);
  return release.issue !== 'UPSTREAM_CHANGED' && assets.length > 0 && assets.every(asset => asset.verified);
}

export async function catalog() {
  const [settings, rows] = await Promise.all([source(), prisma.catalogRelease.findMany({
    where: { engine: ENGINE }, orderBy: { createdAt: 'desc' },
  })]);
  const builtins = native.releases.map(r => ({
    id: 'builtin-' + r.version, label: r.version, version: r.version, origin: 'builtin',
    tag: r.tag, repository: 'apernet/hysteria', published: true, issue: null, revision: 0,
    assets: Object.entries(r.assets ?? {}).map(([arch, a]) => ({ arch, ...a, verified: true })),
  }));
  return {
    settings: Settings.parse(settings), checkedAt: settings.checkedAt, lastError: settings.lastError,
    recommended: settings.recommended ?? native.pinned,
    releases: [...rows.map(r => {
      const assets = hysteriaAssets(r);
      const missingUrl = assets.some(file => !file.url);
      return {
        id: r.id, label: r.label, version: r.version, origin: r.origin, tag: r.tag, repository: r.repository,
        ...(r.published && r.origin === 'custom' && missingUrl ? { requiresRelink: true } : {}),
        published: r.published && !missingUrl, issue: missingUrl ? 'ARTIFACT_URL_REQUIRED' : r.issue, revision: r.revision, assets,
      };
    }), ...builtins],
  };
}
export async function published(label: string, db: Prisma.TransactionClient = prisma) {
  return db.catalogRelease.findFirst({ where: { engine: ENGINE, label, published: true } });
}
export const catalogComponents = [ENGINE, ...adapterSchema.options.map(managedComponent)] as const;

export function managedSelection(adapter: ManagedAdapter, label: string | undefined) {
  const at = label?.indexOf('@') ?? -1;
  if (!label || at === -1) {
    return { catalogId: adapter, version: label && (coreReleaseOf(managedComponent(adapter), label)?.version ?? label) };
  }
  const catalogId = label.slice(0, at);
  if (!z.uuid().safeParse(catalogId).success) throw new CatalogError(400, 'INVALID_CATALOG_SELECTION');
  return { catalogId, version: label.slice(at + 1) };
}

export async function resolveNodeCatalog(intent: NodeCoreVersions, engines: readonly string[], db: Prisma.TransactionClient = prisma) {
  const others = { ...intent };
  for (const adapter of adapterSchema.options) delete others[managedComponent(adapter)];
  const versions = await resolveHysteriaCatalog(others, engines, db);
  for (const adapter of adapterSchema.options) {
    const component = managedComponent(adapter);
    if (!engines.includes(adapter) && !intent[component]) continue;
    const { catalogId, version } = managedSelection(adapter, intent[component]);
    const selected = version ?? (await db.xrayCatalogPolicy.findUnique({
      where: { catalogId }, select: { recommended: true },
    }))?.recommended ?? CORE_VERSIONS[component].pinned;
    if (!selected) throw new CatalogError(409, 'RELEASE_UNAVAILABLE');
    const { resolveManagedAsset } = await import('./xray-catalog.js');
    versions[component] = await resolveManagedAsset(catalogId, selected, db, adapter);
  }
  return versions;
}

async function resolveHysteriaCatalog(intent: NodeCoreVersions, engines: readonly string[], db: Prisma.TransactionClient = prisma) {
  // A node without Hysteria has no dependency on the catalogue or its default.
  const { hysteria, ...others } = intent;
  if (!engines.includes(ENGINE) && !hysteria) return resolveCoreVersions(others);
  const selected = hysteria ?? (await db.coreReleaseSource.findUnique({ where: { engine: ENGINE } }))?.recommended;
  if (!selected || native.releases.some(r => r.version === selected)) {
    return resolveCoreVersions(selected ? { ...others, hysteria: selected } : intent);
  }
  const row = await published(selected, db);
  if (!row || !allowed(row.version)) throw new CatalogError(409, 'RELEASE_UNAVAILABLE');
  const versions = resolveCoreVersions(others);
  const assets: Partial<Record<CoreArch, { file: string; sha256: string; url: string }>> = {};
  for (const asset of hysteriaAssets(row)) {
    if (!asset.url) throw new CatalogError(409, 'ARTIFACT_URL_REQUIRED');
    if (!asset.verified || !asset.sha256) throw new CatalogError(409, 'UNVERIFIED_ARTIFACT');
    assets[asset.arch] = { file: asset.file, sha256: asset.sha256, url: asset.url };
  }
  versions.hysteria = { version: row.version, tag: row.tag ?? row.label, assets, catalog: true };
  return versions;
}
