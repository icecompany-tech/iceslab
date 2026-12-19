import {
  CORE_ARCHES,
  CORE_VERSIONS,
  compareCoreVersions,
  coreReleaseOf,
  judgeCoreVersion,
  type CoreArch,
  type CoreRelease,
} from '@iceslab/shared';
import { z } from 'zod';
import { prisma } from '../../prisma.js';
import type { Prisma, XrayCatalogVersion } from '../../generated/prisma/client.js';
import { CatalogError, Digest, GitHubRepository, ensure } from './catalog.js';
import { githubAssetUrl, validateAssetUrl } from './artifact-url.js';
import { managedLinkInput, requireManagedEntry } from './entries.js';
import { isManagedAdapter, managedArches, managedComponent, primarySources, type ManagedAdapter } from './managed-adapters.js';

export const archSchema = z.enum(CORE_ARCHES);
export const archesSchema = archSchema
  .array()
  .min(1)
  .max(CORE_ARCHES.length)
  .refine((a) => new Set(a).size === a.length);
export const visibilitySchema = z.enum(['always', 'auto', 'hidden']);
export const versionSchema = z
  .string()
  .max(64)
  .regex(/^\d{1,6}\.\d{1,6}\.\d{1,6}(?:-[a-zA-Z0-9.]+)?$/);
const origins = z.enum(['builtin', 'manual', 'auto', 'discovered', 'custom']);
export type Visibility = z.infer<typeof visibilitySchema>;
export const repositorySchema = GitHubRepository;
export const policyInput = z.object({
  repository: repositorySchema,
  enabled: z.boolean(),
  prereleases: z.boolean(),
  intervalHours: z.union([z.literal(1), z.literal(6), z.literal(24)]),
  arches: archesSchema,
});
const assetSchema = z.object({
  arch: archSchema,
  file: z.string(),
  url: z.string().optional(),
  sha256: Digest.nullable(),
  verified: z.boolean(),
  issue: z.string().nullable(),
});
export const runSchema = z.object({
  at: z.string(),
  releases: z.array(z.object({ version: versionSchema, assets: assetSchema.omit({ sha256: true }).array() })),
});
export type ManagedRun = z.infer<typeof runSchema>;
export type ManagedAsset = z.infer<typeof assetSchema>;
export type ManagedRow = {
  version: string;
  tag: string;
  repository: string | null;
  origin: z.infer<typeof origins>;
  visibility: Visibility;
  compatible: boolean;
  visibleArches: CoreArch[];
  assets: ManagedAsset[];
};
type Db = Prisma.TransactionClient;
const defaults = (catalogId: string, adapter: ManagedAdapter, repository: string | null) => ({
  catalogId,
  repository,
  enabled: false,
  prereleases: false,
  intervalHours: 6,
  arches: [...managedArches(adapter)],
  recommended: isManagedAdapter(catalogId) ? CORE_VERSIONS[managedComponent(adapter)].pinned : null,
  checkedAt: null,
  lastError: null,
});

export function compatible(adapter: ManagedAdapter, version: string) {
  if (!versionSchema.safeParse(version).success) return false;
  const kind = judgeCoreVersion(managedComponent(adapter), version).kind;
  return kind !== 'unknown' && kind !== 'known-bad' && kind !== 'above-ceiling';
}

// All policy and version writers take this row lock. No network I/O occurs in a DB transaction.
export async function lockCatalog(catalogId: string, db: Db) {
  const entry = await requireManagedEntry(catalogId, db);
  await db.xrayCatalogPolicy.upsert({
    where: { catalogId },
    create: defaults(catalogId, entry.adapter, entry.repository),
    update: {},
  });
  await db.$queryRaw`SELECT catalog_id FROM xray_catalog_policies WHERE catalog_id = ${catalogId} FOR UPDATE`;
}

// Old GitHub rows can be served directly from their recorded source. An old local
// build keeps its pin and digest until the operator supplies its external URL.
function sourceAsset(row: XrayCatalogVersion, asset: ManagedAsset): ManagedAsset {
  let url: string | undefined;
  try {
    if (asset.url) url = validateAssetUrl(asset.url);
    else if (row.origin !== 'custom' && row.repository) url = githubAssetUrl(row.repository, row.tag, asset.file);
  } catch (error) {
    if (!(error instanceof CatalogError)) throw error;
  }
  if (!url) {
    return { arch: asset.arch, file: asset.file, sha256: asset.sha256, verified: false,
      issue: asset.url ? 'ARTIFACT_URL_INVALID' : 'ARTIFACT_URL_REQUIRED' };
  }
  return { ...asset, url, verified: asset.verified && Boolean(asset.sha256) && asset.issue !== 'UPSTREAM_CHANGED' };
}

function catalogReleases(adapter: ManagedAdapter, catalogId: string, stored: XrayCatalogVersion[], recommended: string | null) {
  const rows = new Map<string, ManagedRow>();
  const arches = managedArches(adapter);
  if (catalogId === adapter) {
    for (const r of CORE_VERSIONS[managedComponent(adapter)].releases)
      rows.set(r.version, {
        version: r.version,
        tag: r.tag,
        repository: r.repo ?? primarySources[adapter].repository,
        origin: 'builtin',
        visibility: 'always',
        compatible: compatible(adapter, r.version),
        visibleArches: [],
        assets: arches.flatMap((arch) => {
          const a = r.assets?.[arch];
          return a ? [{ arch, file: a.file, sha256: a.sha256, verified: true, issue: null }] : [];
        }),
      });
  }
  for (const row of stored) {
    const builtin = rows.get(row.version);
    if (builtin) {
      builtin.visibility = visibilitySchema.parse(row.visibility);
      continue;
    }
    rows.set(row.version, {
      version: row.version,
      tag: row.tag,
      repository: row.repository,
      origin: origins.parse(row.origin),
      visibility: visibilitySchema.parse(row.visibility),
      compatible: compatible(adapter, row.version),
      visibleArches: [],
      assets: assetSchema.array().parse(row.assets)
        .filter((asset) => arches.includes(asset.arch))
        .map((asset) => sourceAsset(row, asset)),
    });
  }
  const releases = [...rows.values()].sort(
    (a, b) => compareCoreVersions(b.version, a.version) ?? b.version.localeCompare(a.version),
  );
  for (const arch of arches) {
    const verified = releases.filter(
      (r) => r.compatible && r.visibility !== 'hidden' && r.assets.some((a) => a.arch === arch && a.verified),
    );
    const newest = verified.find((r) => r.visibility === 'auto');
    for (const row of verified)
      if (row === newest || row.visibility === 'always' || row.version === recommended)
        row.visibleArches.push(arch);
  }
  return releases;
}

export async function managedCatalog(catalogId: string, db: Db = prisma, expectedAdapter?: ManagedAdapter) {
  const entry = await requireManagedEntry(catalogId, db, expectedAdapter);
  const stored = await db.xrayCatalogPolicy.findUnique({ where: { catalogId }, include: { releases: true } });
  const policy = stored ?? defaults(catalogId, entry.adapter, entry.repository);
  const supported = managedArches(entry.adapter);
  const { repository, enabled, prereleases, intervalHours, arches, recommended, checkedAt, lastError } =
    policy;
  return {
    settings: { repository, enabled, prereleases, intervalHours, arches: archSchema.array().parse(arches).filter(a => supported.includes(a)) },
    versionCeiling: CORE_VERSIONS[managedComponent(entry.adapter)].ceiling?.max ?? null,
    recommended,
    checkedAt,
    lastRun: stored?.lastRun ? runSchema.parse(stored.lastRun) : null,
    nextCheckAt: enabled && checkedAt ? new Date(+checkedAt + intervalHours * 3600000) : null,
    lastError,
    releases: catalogReleases(entry.adapter, catalogId, stored?.releases ?? [], recommended),
  };
}

function installChoices(catalogId: string, rows: ManagedRow[], arch?: CoreArch) {
  return rows
    .filter((r) => (arch ? r.visibleArches.includes(arch) : r.visibleArches.length > 0))
    .map((r) => ({
      label: isManagedAdapter(catalogId) ? r.version : catalogId + '@' + r.version,
      version: r.version,
      arches: r.visibleArches,
    }));
}

export async function managedChoices(catalogId: string, arch?: CoreArch, db: Db = prisma, expectedAdapter?: ManagedAdapter) {
  const state = await managedCatalog(catalogId, db, expectedAdapter);
  const releases = installChoices(catalogId, state.releases, arch);
  return {
    recommended: releases.some((r) => r.version === state.recommended) ? state.recommended : null,
    releases,
  };
}

// Read the whole picker in one snapshot, without one round trip per source or any archive bytes.
export async function wizardChoices(adapter: ManagedAdapter, arch?: CoreArch) {
  const { sources, policies } = await prisma.$transaction(async (db) => {
    const entries = await db.coreCatalogEntry.findMany({
      where: { adapter },
      select: { id: true, name: true },
      orderBy: { nameKey: 'asc' },
    });
    const sources = [{ id: adapter, name: primarySources[adapter].name }, ...entries];
    const policies = await db.xrayCatalogPolicy.findMany({
      where: { catalogId: { in: sources.map(({ id }) => id) } },
      select: { catalogId: true, recommended: true, releases: true },
    });
    return { sources, policies };
  }, { isolationLevel: 'RepeatableRead' });
  const byId = new Map(policies.map((policy) => [policy.catalogId, policy]));
  const primary = byId.get(adapter);
  const recommended = primary ? primary.recommended : CORE_VERSIONS[managedComponent(adapter)].pinned;
  const releases = sources.flatMap(({ id }) => {
    const policy = byId.get(id);
    const sourceDefault = id === adapter ? recommended : policy?.recommended ?? null;
    return installChoices(id, catalogReleases(adapter, id, policy?.releases ?? [], sourceDefault), arch);
  });
  return { sources, releases, recommended: releases.some((r) => r.label === recommended) ? recommended : null };
}

export async function resolveManagedAsset(
  catalogId: string,
  version: string,
  db: Db = prisma,
  expectedAdapter?: ManagedAdapter,
): Promise<CoreRelease> {
  const row = (await managedCatalog(catalogId, db, expectedAdapter)).releases.find((r) => r.version === version && r.compatible);
  if (!row || !row.assets.some((a) => a.verified)) throw new CatalogError(409, 'RELEASE_UNAVAILABLE');
  const assets: NonNullable<CoreRelease['assets']> = {};
  for (const a of row.assets)
    if (a.verified && a.sha256) {
      const file = { file: a.file, sha256: a.sha256 };
      if (row.origin === 'builtin') assets[a.arch] = file;
      else if (a.url) assets[a.arch] = { ...file, url: a.url };
    }
  if (row.origin !== 'builtin') return { version, tag: row.tag, assets, catalog: true };
  const repo = isManagedAdapter(catalogId) ? coreReleaseOf(managedComponent(catalogId), version)?.repo : undefined;
  return { version, tag: row.tag, assets, ...(repo ? { repo } : {}) };
}

export async function changeVisibility(catalogId: string, version: string, visibility: Visibility) {
  await prisma.$transaction(async (db) => {
    await lockCatalog(catalogId, db);
    const { recommended, releases } = await managedCatalog(catalogId, db);
    const row = releases.find((r) => r.version === version);
    if (!row) throw new CatalogError(404, 'RELEASE_NOT_FOUND');
    ensure(visibility !== 'hidden' || recommended !== version, 'DEFAULT_CANNOT_BE_HIDDEN', 409);
    ensure(
      visibility === 'hidden' || (row.compatible && row.assets.some((a) => a.verified)),
      'RELEASE_UNAVAILABLE',
      409,
    );
    await db.xrayCatalogVersion.upsert({
      where: { catalogId_version: { catalogId, version } },
      update: { visibility },
      create: {
        catalogId,
        version,
        visibility,
        tag: row.tag,
        repository: row.repository,
        origin: row.origin,
      },
    });
  });
}
export async function setDefault(catalogId: string, version: string) {
  await prisma.$transaction(async (db) => {
    await lockCatalog(catalogId, db);
    const choices = await managedChoices(catalogId, undefined, db);
    ensure(
      choices.releases.some((r) => r.version === version),
      'RELEASE_UNAVAILABLE',
      409,
    );
    await db.xrayCatalogPolicy.update({ where: { catalogId }, data: { recommended: version } });
  });
}

export async function saveManagedLink(catalogId: string, body: unknown) {
  const entry = await requireManagedEntry(catalogId);
  ensure(entry.source === 'custom', 'NOT_FILE_SOURCE', 409);
  const { version, arch, url: suppliedUrl, sha256, visibility } = managedLinkInput.parse(body);
  ensure(compatible(entry.adapter, version), 'VERSION_BLOCKED', 409);
  ensure(managedArches(entry.adapter).includes(arch), 'INVALID_ARCH');
  const url = validateAssetUrl(suppliedUrl);
  const file = decodeURIComponent(new URL(url).pathname.split('/').at(-1)!);
  ensure(entry.adapter !== 'mieru' || file.endsWith('.deb'), 'ARTIFACT_URL_INVALID');
  ensure(entry.adapter !== 'mtproto' || file.endsWith('.tar.gz'), 'ARTIFACT_URL_INVALID');
  await prisma.$transaction(async (db) => {
    await lockCatalog(catalogId, db);
    const state = await managedCatalog(catalogId, db);
    const existing = state.releases.find((r) => r.version === version);
    ensure(!existing || existing.origin === 'custom', 'VERSION_EXISTS', 409);
    const assets = new Map(existing?.assets.map((a) => [a.arch, a]));
    const old = assets.get(arch);
    ensure(!old?.sha256 || old.sha256 === sha256, 'IMMUTABLE_ARTIFACT', 409);
    // Relinking with the recorded digest keeps the version's visibility and node assignments.
    assets.set(arch, { arch, file, url, sha256, verified: true, issue: null });
    const manifest = [...assets.values()];
    await db.xrayCatalogVersion.upsert({
      where: { catalogId_version: { catalogId, version } },
      update: { assets: manifest },
      create: { catalogId, version, origin: 'custom', visibility, tag: 'v' + version, assets: manifest },
    });
  });
  return managedCatalog(catalogId);
}

// The existing Xray callers retain their adapter boundary.
export const xrayCatalog = (id = 'xray', db: Db = prisma) => managedCatalog(id, db, 'xray');
export const xrayChoices = (id = 'xray', arch?: CoreArch, db: Db = prisma) => managedChoices(id, arch, db, 'xray');
export const resolveXrayAsset = (id: string, version: string, db: Db = prisma) => resolveManagedAsset(id, version, db, 'xray');
