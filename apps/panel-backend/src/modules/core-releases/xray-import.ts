import { randomUUID } from 'node:crypto';
import { compareCoreVersions, type CoreArch } from '@iceslab/shared';
import { z } from 'zod';
import { prisma } from '../../prisma.js';
import { Prisma } from '../../generated/prisma/client.js';
import { CatalogError, Digest, ensure } from './catalog.js';
import { githubAssetUrl } from './artifact-url.js';
import { readGithubJson } from './imports.js';
import { requireManagedEntry } from './entries.js';
import {
  archesSchema,
  compatible,
  lockCatalog,
  policyInput,
  runSchema,
  versionSchema,
  visibilitySchema,
  managedCatalog,
  type Visibility,
  type ManagedAsset,
  type ManagedRun,
} from './xray-catalog.js';
import { archiveNames, managedArches, releaseVersion, type ManagedAdapter } from './managed-adapters.js';

const github = z.object({
  tag_name: z.string(),
  draft: z.boolean(),
  prerelease: z.boolean(),
  assets: z.array(z.object({ name: z.string(), digest: z.string().nullish() })),
});
type GithubRelease = z.infer<typeof github>;
type Source = { adapter: ManagedAdapter; repository: string; prereleases: boolean };
type ReleaseTarget = { tag: string | null; arch?: CoreArch; file?: string };
const validTag = (source: Source, tag: string) => versionSchema.safeParse(releaseVersion(source.adapter, tag)).success;
export const downloadInput = z.union([
  z.object({
    tag: z.string().min(1).max(80),
    releaseUrl: z.never().optional(),
    arches: archesSchema,
    visibility: visibilitySchema,
  }),
  z.object({
    releaseUrl: z.string().trim().min(1).max(2048),
    tag: z.never().optional(),
    arches: archesSchema.optional(),
    visibility: visibilitySchema.default('always'),
  }),
]);

// Use the pasted link only to identify a release. All requests use the configured source.
function releaseFromLink(link: string, source: Source): ReleaseTarget {
  const url = URL.parse(link);
  if (!url || url.origin !== 'https://github.com' || url.username || url.password)
    throw new CatalogError(400, 'RELEASE_LINK_INVALID');
  const [, owner, repo, ...route] = url.pathname.replace(/\/$/, '').split('/');
  ensure(owner && repo, 'RELEASE_LINK_INVALID');
  ensure((owner + '/' + repo).toLowerCase() === source.repository.toLowerCase(), 'RELEASE_REPOSITORY_MISMATCH');
  const path = route.join('/');
  if (!path || path === 'releases' || path === 'releases/latest') return { tag: null };

  const [section, kind, tag, file] = route;
  if (section === 'releases' && tag && validTag(source, tag)) {
    if (kind === 'tag' && route.length === 3) return { tag };
    if (kind === 'download' && route.length === 4 && file) {
      const version = releaseVersion(source.adapter, tag);
      const arch = managedArches(source.adapter).find((candidate) => archiveNames(source.adapter, version, candidate).includes(file));
      if (arch) return { tag, arch, file };
    }
  }
  throw new CatalogError(400, 'RELEASE_LINK_INVALID');
}

// Bound the entire metadata scan, including pagination.
const importDeadline = () => AbortSignal.timeout(240_000);
async function readJson(url: string, deadline: AbortSignal, notFoundCode?: string): Promise<unknown> {
  const signal = AbortSignal.any([deadline, AbortSignal.timeout(60_000)]);
  return readGithubJson(url, 12 * 1024 * 1024, signal, notFoundCode);
}
function githubUrl(repository: string) {
  return 'https://api.github.com/repos/' + repository + '/releases';
}
function files(source: Source, row: GithubRelease, preferred?: string) {
  const version = releaseVersion(source.adapter, row.tag_name);
  return managedArches(source.adapter).flatMap((arch) => {
    const names = archiveNames(source.adapter, version, arch);
    const file = preferred && names.includes(preferred) ? preferred : names.find((n) => row.assets.some((a) => a.name === n));
    if (!file) return [];
    const asset = row.assets.find((a) => a.name === file);
    if (!asset) return [];
    const sha = Digest.safeParse(asset.digest?.replace(/^sha256:/, ''));
    const url = githubAssetUrl(source.repository, row.tag_name, file);
    return [{ arch, file, url, sha256: sha.success ? sha.data : null, verified: false, issue: null }];
  });
}
async function sourceFor(catalogId: string): Promise<Source> {
  const entry = await requireManagedEntry(catalogId);
  const policy = await prisma.xrayCatalogPolicy.findUnique({ where: { catalogId } });
  const repository = policy?.repository ?? entry.repository;
  if (entry.source !== 'github' || !repository) throw new CatalogError(409, 'NO_GITHUB_SOURCE');
  return { adapter: entry.adapter, repository, prereleases: policy?.prereleases ?? false };
}
async function readRelease(source: Source, tag: string | null, deadline: AbortSignal) {
  if (tag !== null) ensure(validTag(source, tag), 'RELEASE_LINK_INVALID');
  const path = tag === null ? '/latest' : '/tags/' + encodeURIComponent(tag);
  const row = github.parse(await readJson(githubUrl(source.repository) + path, deadline, 'RELEASE_NOT_FOUND'));
  // Multi-component repositories and client-only Mieru releases can have a latest
  // tag without a server package for this adapter.
  if (tag === null && source.adapter !== 'xray' && (!validTag(source, row.tag_name) || !files(source, row).length)) {
    const stable = (await list({ ...source, prereleases: false }, deadline))
      .filter((release) => compatible(source.adapter, releaseVersion(source.adapter, release.tag_name)));
    stable.sort((a, b) => compareCoreVersions(releaseVersion(source.adapter, b.tag_name), releaseVersion(source.adapter, a.tag_name)) ?? 0);
    if (!stable[0]) throw new CatalogError(404, 'RELEASE_NOT_FOUND');
    return stable[0];
  }
  ensure(
    validTag(source, row.tag_name) &&
      (tag === null || row.tag_name === tag) &&
      !row.draft &&
      (!row.prerelease || (tag !== null && source.prereleases)),
    'RELEASE_UNAVAILABLE',
    409,
  );
  return row;
}
async function list(source: Source, deadline: AbortSignal) {
  const rows: GithubRelease[] = [];
  // Retain metadata only for real release tags with at least one matching Linux file.
  for (let page = 1; ; page++) {
    const batch = github
      .array()
      .parse(await readJson(githubUrl(source.repository) + '?per_page=100&page=' + page, deadline));
    for (const r of batch)
      if (
        !r.draft &&
        (!r.prerelease || source.prereleases) &&
        validTag(source, r.tag_name) &&
        files(source, r).length
      )
        rows.push(r);
    if (batch.length < 100) return rows;
    if (page >= 20) throw new CatalogError(502, 'SOURCE_LIST_TOO_LARGE');
  }
}
export async function managedUpstream(catalogId: string) {
  const source = await sourceFor(catalogId);
  const rows = await list(source, importDeadline());
  return {
    releases: rows
      .filter((r) => compatible(source.adapter, releaseVersion(source.adapter, r.tag_name)))
      .map((r) => ({
        version: releaseVersion(source.adapter, r.tag_name),
        tag: r.tag_name,
        prerelease: r.prerelease,
        assets: files(source, r).map(({ arch, file }) => ({ arch, file })),
      })),
  };
}
async function registerRelease(
  catalogId: string,
  source: Source,
  row: GithubRelease,
  arches: CoreArch[],
  origin: 'manual' | 'auto',
  visibility?: Visibility,
  scanId?: string,
  preferredFile?: string,
) {
  const version = releaseVersion(source.adapter, row.tag_name);
  ensure(compatible(source.adapter, version), 'VERSION_BLOCKED', 409);
  const available = files(source, row, preferredFile);
  return prisma.$transaction(async (db) => {
    await lockCatalog(catalogId, db);
    const policy = await db.xrayCatalogPolicy.findUniqueOrThrow({ where: { catalogId } });
    ensure(
      policy.repository?.toLowerCase() === source.repository.toLowerCase() && (!scanId || policy.scanId === scanId),
      'SOURCE_CHANGED', 409,
    );
    const state = await managedCatalog(catalogId, db);
    const current = state.releases.find((r) => r.version === version);
    ensure(!current || (current.origin !== 'custom' && current.repository?.toLowerCase() === source.repository.toLowerCase()),
      'VERSION_EXISTS', 409);
    if (visibility === 'hidden') ensure(state.recommended !== version, 'DEFAULT_CANNOT_BE_HIDDEN', 409);

    const resultFor = (assets: ManagedAsset[]) => ({ version, assets: assets.filter((a) => arches.includes(a.arch)) });
    if (current?.origin === 'builtin') {
      if (visibility && visibility !== current.visibility) {
        await db.xrayCatalogVersion.upsert({
          where: { catalogId_version: { catalogId, version } },
          create: { catalogId, version, tag: current.tag, repository: current.repository, origin: 'builtin', visibility },
          update: { visibility },
        });
      }
      return resultFor(current.assets);
    }
    const manifest = new Map<string, ManagedAsset>((current?.assets ?? available).map((a) => [a.arch, a]));
    for (const arch of arches) {
      const remote = available.find((asset) => asset.arch === arch);
      const prior = manifest.get(arch);
      // Keep a once-registered digest immutable even when GitHub replaces or removes the file.
      if (prior?.sha256 && (prior.verified || prior.issue === 'UPSTREAM_CHANGED') && prior.sha256 !== remote?.sha256) {
        manifest.set(arch, { ...prior, verified: false, issue: 'UPSTREAM_CHANGED' });
      } else if (remote) {
        manifest.set(arch, { ...remote, verified: Boolean(remote.sha256), issue: remote.sha256 ? null : 'MISSING_CHECKSUM' });
      } else {
        manifest.set(arch, { arch, file: archiveNames(source.adapter, version, arch)[0]!, sha256: null, verified: false, issue: 'NO_FILES' });
      }
    }
    const assets = [...manifest.values()];
    const keptOrigin = current && current.origin !== 'discovered' ? current.origin : origin;
    await db.xrayCatalogVersion.upsert({
      where: { catalogId_version: { catalogId, version } },
      create: { catalogId, version, tag: row.tag_name, repository: source.repository, assets,
        visibility: visibility ?? 'auto', origin: keptOrigin },
      update: { assets, origin: keptOrigin, ...(visibility ? { visibility } : {}) },
    });
    return resultFor(assets);
  });
}
export async function downloadManaged(catalogId: string, input: z.infer<typeof downloadInput>) {
  const source = await sourceFor(catalogId);
  const target: ReleaseTarget =
    input.releaseUrl !== undefined ? releaseFromLink(input.releaseUrl, source) : { tag: input.tag };
  const requested = input.arches;
  if (requested) ensure(requested.every(arch => managedArches(source.adapter).includes(arch)), 'INVALID_ARCH');
  if (target.arch && requested)
    ensure(requested.length === 1 && requested[0] === target.arch, 'INVALID_ARCH');
  const deadline = importDeadline();
  const release = await readRelease(source, target.tag, deadline);
  const available = files(source, release, target.file).map((asset) => asset.arch);
  if (target.arch) ensure(available.includes(target.arch), 'NO_FILES', 409);
  const arches = target.arch ? [target.arch] : requested ?? available;
  ensure(arches.length > 0, 'NO_FILES', 409);
  return registerRelease(catalogId, source, release, arches, 'manual', input.visibility, undefined, target.file);
}
export async function retryManaged(catalogId: string, version: string, arch: CoreArch) {
  const row = (await managedCatalog(catalogId)).releases.find((r) => r.version === version);
  if (!row?.repository || row.origin === 'builtin' || row.origin === 'custom')
    throw new CatalogError(409, 'RELEASE_UNAVAILABLE');
  const source = await sourceFor(catalogId);
  ensure(managedArches(source.adapter).includes(arch), 'INVALID_ARCH');
  ensure(source.repository.toLowerCase() === row.repository.toLowerCase(), 'SOURCE_CHANGED', 409);
  const deadline = importDeadline();
  const retried = await registerRelease(
    catalogId,
    source,
    await readRelease(source, row.tag, deadline),
    [arch],
    row.origin === 'auto' ? 'auto' : 'manual',
    undefined,
    undefined,
    row.assets.find((a) => a.arch === arch)?.file,
  );
  await prisma.$transaction(async (db) => {
    await lockCatalog(catalogId, db);
    const { lastRun } = await db.xrayCatalogPolicy.findUniqueOrThrow({ where: { catalogId } });
    const prior = runSchema.safeParse(lastRun);
    if (!prior.success) return;
    const previous = prior.data.releases.find((r) => r.version === version);
    if (!previous || !previous.assets.some((a) => a.arch === arch)) return;
    const [result] = retried.assets;
    if (result) previous.assets = previous.assets.map((a) => (a.arch === arch ? result : a));
    await db.xrayCatalogPolicy.update({
      where: { catalogId },
      data: { lastRun: runSchema.parse(prior.data) },
    });
  });
}
export async function setManagedSource(catalogId: string, input: z.infer<typeof policyInput>) {
  const entry = await requireManagedEntry(catalogId);
  ensure(entry.source === 'github', 'NO_GITHUB_SOURCE', 409);
  ensure(input.arches.every(arch => managedArches(entry.adapter).includes(arch)), 'INVALID_ARCH');
  await prisma.$transaction(async (db) => {
    await lockCatalog(catalogId, db);
    const old = await db.xrayCatalogPolicy.findUniqueOrThrow({ where: { catalogId } });
    ensure(!old.leaseUntil || +old.leaseUntil <= Date.now(), 'SCAN_RUNNING', 409);
    await db.xrayCatalogPolicy.update({
      where: { catalogId },
      data: {
        ...input,
        ...(old.repository?.toLowerCase() !== input.repository.toLowerCase()
          ? { checkedAt: null, lastError: null, lastRun: Prisma.DbNull }
          : {}),
      },
    });
  });
}
export async function scanManaged(catalogId: string, force: boolean) {
  const scanId = randomUUID();
  const policy = await prisma.$transaction(async (db) => {
    await lockCatalog(catalogId, db);
    const old = await db.xrayCatalogPolicy.findUniqueOrThrow({ where: { catalogId } });
    if (
      !force &&
      (!old.enabled || (old.checkedAt && Date.now() - +old.checkedAt < old.intervalHours * 3600000))
    )
      return null;
    if (old.leaseUntil && +old.leaseUntil > Date.now()) {
      if (force) throw new CatalogError(409, 'SCAN_RUNNING');
      return null;
    }
    return db.xrayCatalogPolicy.update({
      where: { catalogId },
      data: { scanId, leaseUntil: new Date(Date.now() + 600000) },
    });
  });
  if (!policy) return;
  const deadline = importDeadline();
  const results: ManagedRun['releases'] = [];
  const finish = (lastError: string | null) => {
    const checkedAt = new Date();
    return prisma.xrayCatalogPolicy.updateMany({
      where: { catalogId, scanId },
      data: {
        checkedAt,
        lastError,
        lastRun: runSchema.parse({ at: checkedAt.toISOString(), releases: results }),
      },
    });
  };
  try {
    const source = await sourceFor(catalogId);
    const rows = (await list(source, deadline)).filter((r) => compatible(source.adapter, releaseVersion(source.adapter, r.tag_name)));
    rows.sort(
      (a, b) =>
        compareCoreVersions(releaseVersion(source.adapter, b.tag_name), releaseVersion(source.adapter, a.tag_name)) ??
        b.tag_name.localeCompare(a.tag_name),
    );
    const existing = (await managedCatalog(catalogId)).releases;
    // Keep older discoveries available for explicit registration.
    const seen = new Set(existing.map((r) => r.version));
    const fresh = rows
      .filter((r) => !seen.has(releaseVersion(source.adapter, r.tag_name)))
      .map((r) => ({
        catalogId,
        version: releaseVersion(source.adapter, r.tag_name),
        origin: 'discovered',
        visibility: 'auto',
        tag: r.tag_name,
        repository: source.repository,
        assets: files(source, r),
      }));
    if (fresh.length)
      await prisma.$transaction(async (db) => {
        await lockCatalog(catalogId, db);
        const active = await db.xrayCatalogPolicy.findUniqueOrThrow({ where: { catalogId } });
        ensure(active.scanId === scanId, 'SOURCE_CHANGED', 409);
        await db.xrayCatalogVersion.createMany({ data: fresh, skipDuplicates: true });
      });
    // Register the newest eligible release for each configured architecture.
    const wanted = new Map<GithubRelease, CoreArch[]>();
    for (const arch of managedArches(source.adapter).filter((a) => policy.arches.includes(a))) {
      const row = rows.find(
        (r) =>
          files(source, r).some((f) => f.arch === arch) &&
          !existing.some(
            (e) =>
              e.version === releaseVersion(source.adapter, r.tag_name) &&
              (e.visibility === 'hidden' ||
                e.origin === 'custom' ||
                e.repository?.toLowerCase() !== source.repository.toLowerCase()),
          ),
      );
      if (row) wanted.set(row, [...(wanted.get(row) ?? []), arch]);
    }
    for (const [row, arches] of wanted)
      results.push(await registerRelease(catalogId, source, row, arches, 'auto', undefined, scanId));
    await finish(null);
  } catch (error) {
    await finish(error instanceof CatalogError ? error.message : 'IMPORT_FAILED');
    throw error;
  } finally {
    await prisma.xrayCatalogPolicy.updateMany({
      where: { catalogId, scanId },
      data: { scanId: null, leaseUntil: null },
    });
  }
}
export async function scanDueManaged() {
  const policies = await prisma.xrayCatalogPolicy.findMany({
    where: { enabled: true },
    select: { catalogId: true },
  });
  const failures: unknown[] = [];
  for (const { catalogId } of policies)
    try {
      await scanManaged(catalogId, false);
    } catch (error) {
      failures.push(error);
    }
  if (failures.length) throw new AggregateError(failures, 'Managed core catalogue scan failed');
}

export const scanDueXray = scanDueManaged;
