import { createHash, createHmac, timingSafeEqual } from 'node:crypto';
import { CORE_ARCHES, CORE_VERSIONS, coreReleaseOf, judgeCoreVersion, type CoreArch, type NodeCoreVersions, resolveCoreVersions } from '@iceslab/shared';
import { z } from 'zod';
import { config } from '../../config.js';
import { prisma } from '../../prisma.js';
import type { Prisma } from '../../generated/prisma/client.js';

export const ENGINE = 'hysteria';
export const MAX_FILE = 64 * 1024 * 1024;
export const Label = z.string().regex(/^[0-9A-Za-z][0-9A-Za-z.+_-]{0,63}$/);
export const Version = z.string().regex(/^\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?$/).max(64);
export const Digest = z.string().regex(/^[a-f0-9]{64}$/);
export const Asset = z.object({
  arch: z.enum(CORE_ARCHES), file: z.string().regex(/^[a-zA-Z0-9][a-zA-Z0-9_.+-]{0,127}$/),
  sha256: Digest.nullable(), verified: z.boolean(),
});
export type AssetMeta = z.infer<typeof Asset>;
export const GitHubRepository = z.string().max(165).regex(/^[a-z0-9][a-z0-9-]*\/[a-z0-9][a-z0-9._-]*$/i);
export const Settings = z.object({
  repository: z.string().regex(/^[a-z0-9-]+\/[a-z0-9_.-]+$/i).max(165),
  enabled: z.boolean(), prereleases: z.boolean(), autoPublish: z.boolean(),
  intervalHours: z.union([z.literal(1), z.literal(6), z.literal(24)]),
});
export class CatalogError extends Error {
  constructor(readonly status: number, message: string) { super(message); }
  get statusCode() { return this.status; }
}
export const ensure = (ok: unknown, message: string, status = 400): void => {
  if (!ok) throw new CatalogError(status, message);
};
export const native = CORE_VERSIONS.hysteria;
export function allowed(version: string) {
  const result = judgeCoreVersion(ENGINE, version);
  return version.startsWith('2.') && result.kind !== 'known-bad' && result.kind !== 'above-ceiling';
}
export function artifactOrigin() {
  const origin = new URL(config.PUBLIC_URL);
  ensure(origin.protocol === 'https:', 'CATALOG_REQUIRES_HTTPS', 409);
  return origin;
}
export function source() {
  return prisma.coreReleaseSource.upsert({ where: { engine: ENGINE }, update: {}, create: { engine: ENGINE } });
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
    releases: [...rows.map(r => ({
      id: r.id, label: r.label, version: r.version, origin: r.origin, tag: r.tag, repository: r.repository,
      published: r.published, issue: r.issue, revision: r.revision, assets: Asset.array().parse(r.manifest),
    })), ...builtins],
  };
}
export function keyFor(sha: string) {
  return createHmac('sha256', config.JWT_SECRET).update('iceslab/core-artifact/v1/' + sha).digest('hex');
}
export function mayDownload(sha: string, key: string) {
  return Digest.safeParse(key).success && timingSafeEqual(Buffer.from(key), Buffer.from(keyFor(sha)));
}
export function verifyBytes(bytes: Uint8Array, sha: string, arch: CoreArch) {
  ensure(bytes.length > 0 && bytes.length <= MAX_FILE, 'FILE_SIZE');
  ensure(createHash('sha256').update(bytes).digest('hex') === sha, 'CHECKSUM_MISMATCH');
  const elf = Buffer.from(bytes.buffer, bytes.byteOffset, bytes.byteLength);
  const machine = { amd64: 62, arm64: 183, armv7: 40 }[arch];
  ensure(elf.length >= 52 && elf.readUInt32BE(0) === 0x7f454c46 && elf[5] === 1 &&
    elf[4] === (arch === 'armv7' ? 1 : 2) && [2, 3].includes(elf.readUInt16LE(16)) && elf.readUInt16LE(18) === machine, 'WRONG_BINARY_ARCH');
}
// The files outlive an upstream release rename and are addressed by their verified contents.
export async function keepBytes(tx: Prisma.TransactionClient, sha256: string, bytes: Uint8Array) {
  await tx.$executeRaw`INSERT INTO core_release_blobs (sha256, bytes) VALUES (${sha256}, ${Buffer.from(bytes)}) ON CONFLICT DO NOTHING`;
}
export async function published(label: string, db: Prisma.TransactionClient = prisma) {
  return db.catalogRelease.findFirst({ where: { engine: ENGINE, label, published: true } });
}
export function xraySelection(intent: string | undefined) {
  const at = intent?.indexOf('@') ?? -1;
  if (!intent || at === -1) return { catalogId: 'xray', version: intent && (coreReleaseOf('xray', intent)?.version ?? intent) };
  const catalogId = intent.slice(0, at);
  if (!z.uuid().safeParse(catalogId).success) throw new CatalogError(400, 'INVALID_CATALOG_SELECTION');
  return { catalogId, version: intent.slice(at + 1) };
}

export async function resolveNodeCatalog(intent: NodeCoreVersions, engines: readonly string[], db: Prisma.TransactionClient = prisma) {
  const { xray, ...others } = intent;
  const versions = await resolveHysteriaCatalog(others, engines, db);
  if (!engines.includes('xray') && !xray) return versions;
  const { catalogId, version } = xraySelection(xray);
  const { resolveXrayAsset } = await import('./xray-catalog.js');
  const selected = version ?? (await db.xrayCatalogPolicy.findUnique({
    where: { catalogId }, select: { recommended: true },
  }))?.recommended ?? CORE_VERSIONS.xray.pinned;
  if (!selected) throw new CatalogError(409, 'RELEASE_UNAVAILABLE');
  versions.xray = await resolveXrayAsset(catalogId, selected, db);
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
  for (const asset of Asset.array().parse(row.manifest)) {
    if (!asset.verified || !asset.sha256) throw new CatalogError(409, 'UNVERIFIED_ARTIFACT');
    const url = new URL('/api/internal/core-files/' + asset.sha256 + '/' + keyFor(asset.sha256), artifactOrigin());
    assets[asset.arch] = { file: asset.file, sha256: asset.sha256, url: url.href };
  }
  versions.hysteria = { version: row.version, tag: row.tag ?? row.label, assets, catalog: true };
  return versions;
}
