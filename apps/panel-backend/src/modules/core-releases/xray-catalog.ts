import {
  CORE_ARCHES,
  CORE_VERSIONS,
  compareCoreVersions,
  judgeCoreVersion,
  type CoreArch,
  type CoreRelease,
} from '@iceslab/shared';
import { z } from 'zod';
import { prisma } from '../../prisma.js';
import type { Prisma } from '../../generated/prisma/client.js';
import { artifactOrigin, CatalogError, Digest, GitHubRepository, ensure, keepBytes, keyFor } from './catalog.js';
import { requireXrayEntry } from './entries.js';
import { verifyXrayZip, xrayFile } from './xray-archive.js';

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
  sha256: Digest.nullable(),
  verified: z.boolean(),
  issue: z.string().nullable(),
});
export const runSchema = z.object({
  at: z.string(),
  releases: z.array(z.object({ version: versionSchema, assets: assetSchema.omit({ sha256: true }).array() })),
});
export type XrayRun = z.infer<typeof runSchema>;
export type XrayAsset = z.infer<typeof assetSchema>;
export type XrayRow = {
  version: string;
  tag: string;
  repository: string | null;
  origin: z.infer<typeof origins>;
  visibility: Visibility;
  compatible: boolean;
  visibleArches: CoreArch[];
  assets: XrayAsset[];
};
type Db = Prisma.TransactionClient;
const native = CORE_VERSIONS.xray;
export const defaultXrayRepo = 'XTLS/Xray-core';
const defaults = (catalogId: string, repository: string | null) => ({
  catalogId,
  repository,
  enabled: false,
  prereleases: false,
  intervalHours: 6,
  arches: [...CORE_ARCHES],
  recommended: catalogId === 'xray' ? native.pinned : null,
  checkedAt: null,
  lastError: null,
});

export function compatible(version: string) {
  if (!versionSchema.safeParse(version).success) return false;
  const kind = judgeCoreVersion('xray', version).kind;
  return kind !== 'unknown' && kind !== 'known-bad' && kind !== 'above-ceiling';
}

// All policy and version writers take this row lock. No network I/O occurs in a DB transaction.
export async function lockXray(catalogId: string, db: Db) {
  const entry = await requireXrayEntry(catalogId, db);
  await db.xrayCatalogPolicy.upsert({
    where: { catalogId },
    create: defaults(catalogId, entry.repository),
    update: {},
  });
  await db.$queryRaw`SELECT catalog_id FROM xray_catalog_policies WHERE catalog_id = ${catalogId} FOR UPDATE`;
}

export async function xrayCatalog(catalogId = 'xray', db: Db = prisma) {
  const entry = await requireXrayEntry(catalogId, db);
  const stored = await db.xrayCatalogPolicy.findUnique({ where: { catalogId }, include: { releases: true } });
  const policy = stored ?? defaults(catalogId, entry.repository);
  const rows = new Map<string, XrayRow>();
  if (catalogId === 'xray') {
    for (const r of native.releases)
      rows.set(r.version, {
        version: r.version,
        tag: r.tag,
        repository: defaultXrayRepo,
        origin: 'builtin',
        visibility: 'always',
        compatible: compatible(r.version),
        visibleArches: [],
        assets: CORE_ARCHES.flatMap((arch) => {
          const a = r.assets?.[arch];
          return a ? [{ arch, file: a.file, sha256: a.sha256, verified: true, issue: null }] : [];
        }),
      });
  }
  for (const row of stored?.releases ?? []) {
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
      compatible: compatible(row.version),
      visibleArches: [],
      assets: assetSchema.array().parse(row.assets),
    });
  }
  const releases = [...rows.values()].sort(
    (a, b) => compareCoreVersions(b.version, a.version) ?? b.version.localeCompare(a.version),
  );
  for (const arch of CORE_ARCHES) {
    const verified = releases.filter(
      (r) => r.compatible && r.visibility !== 'hidden' && r.assets.some((a) => a.arch === arch && a.verified),
    );
    const newest = verified.find((r) => r.visibility === 'auto');
    for (const row of verified)
      if (row === newest || row.visibility === 'always' || row.version === policy.recommended)
        row.visibleArches.push(arch);
  }
  const { repository, enabled, prereleases, intervalHours, arches, recommended, checkedAt, lastError } =
    policy;
  return {
    settings: { repository, enabled, prereleases, intervalHours, arches: archSchema.array().parse(arches) },
    recommended,
    checkedAt,
    lastRun: stored?.lastRun ? runSchema.parse(stored.lastRun) : null,
    nextCheckAt: enabled && checkedAt ? new Date(+checkedAt + intervalHours * 3600000) : null,
    lastError,
    releases,
  };
}
export async function xrayChoices(catalogId = 'xray', arch?: CoreArch, db: Db = prisma) {
  const state = await xrayCatalog(catalogId, db);
  const releases = state.releases
    .filter((r) => (arch ? r.visibleArches.includes(arch) : r.visibleArches.length > 0))
    .map((r) => ({
      label: catalogId === 'xray' ? r.version : catalogId + '@' + r.version,
      version: r.version,
      arches: r.visibleArches,
    }));
  return {
    recommended: releases.some((r) => r.version === state.recommended) ? state.recommended : null,
    releases,
  };
}

export async function resolveXrayAsset(
  catalogId: string,
  version: string,
  db: Db = prisma,
): Promise<CoreRelease> {
  const row = (await xrayCatalog(catalogId, db)).releases.find((r) => r.version === version && r.compatible);
  if (!row || !row.assets.some((a) => a.verified)) throw new CatalogError(409, 'RELEASE_UNAVAILABLE');
  const assets: NonNullable<CoreRelease['assets']> = {};
  for (const a of row.assets)
    if (a.verified && a.sha256) {
      const file = { file: a.file, sha256: a.sha256 };
      assets[a.arch] =
        row.origin === 'builtin'
          ? file
          : {
              ...file,
              url: new URL('/api/internal/core-files/' + a.sha256 + '/' + keyFor(a.sha256), artifactOrigin())
                .href,
            };
    }
  return { version, tag: row.tag, assets, ...(row.origin === 'builtin' ? {} : { catalog: true }) };
}

export async function changeXrayVisibility(catalogId: string, version: string, visibility: Visibility) {
  await prisma.$transaction(async (db) => {
    await lockXray(catalogId, db);
    const { recommended, releases } = await xrayCatalog(catalogId, db);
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
export async function setXrayDefault(catalogId: string, version: string) {
  await prisma.$transaction(async (db) => {
    await lockXray(catalogId, db);
    const choices = await xrayChoices(catalogId, undefined, db);
    ensure(
      choices.releases.some((r) => r.version === version),
      'RELEASE_UNAVAILABLE',
      409,
    );
    await db.xrayCatalogPolicy.update({ where: { catalogId }, data: { recommended: version } });
  });
}

export async function saveXrayUpload(
  catalogId: string,
  version: string,
  files: { arch: CoreArch; sha256: string; bytes: Uint8Array }[],
  visibility: Visibility,
) {
  ensure(compatible(version), 'VERSION_BLOCKED', 409);
  ensure(
    files.length > 0 &&
      files.length <= CORE_ARCHES.length &&
      new Set(files.map((f) => f.arch)).size === files.length,
    'INVALID_ARCH',
  );
  for (const file of files) await verifyXrayZip(file.bytes, file.sha256, file.arch);
  await prisma.$transaction(
    async (db) => {
      await lockXray(catalogId, db);
      const existing = (await xrayCatalog(catalogId, db)).releases.find((r) => r.version === version);
      ensure(!existing || existing.origin === 'custom', 'VERSION_EXISTS', 409);
      const assets = new Map(existing?.assets.map((a) => [a.arch, a]));
      for (const f of files) {
        const old = assets.get(f.arch);
        ensure(!old?.verified || old.sha256 === f.sha256, 'IMMUTABLE_ARTIFACT', 409);
        await keepBytes(db, f.sha256, f.bytes);
        assets.set(f.arch, {
          arch: f.arch,
          file: xrayFile(f.arch),
          sha256: f.sha256,
          verified: true,
          issue: null,
        });
      }
      const manifest = [...assets.values()];
      await db.xrayCatalogVersion.upsert({
        where: { catalogId_version: { catalogId, version } },
        update: { assets: manifest },
        create: { catalogId, version, origin: 'custom', visibility, tag: 'v' + version, assets: manifest },
      });
    },
    { timeout: 60000 },
  );
  return xrayCatalog(catalogId);
}
