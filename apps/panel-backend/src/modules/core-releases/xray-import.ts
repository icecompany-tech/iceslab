import { randomUUID } from 'node:crypto';
import { CORE_ARCHES, compareCoreVersions, type CoreArch } from '@iceslab/shared';
import { z } from 'zod';
import { prisma } from '../../prisma.js';
import { Prisma } from '../../generated/prisma/client.js';
import { CatalogError, Digest, ensure, keepBytes, MAX_FILE } from './catalog.js';
import { fetchBytes } from './imports.js';
import { requireXrayEntry } from './entries.js';
import {
  changeXrayVisibility,
  compatible,
  lockXray,
  policyInput,
  runSchema,
  versionSchema,
  xrayCatalog,
  type Visibility,
  type XrayAsset,
  type XrayRun,
} from './xray-catalog.js';
import { verifyXrayZip, xrayFile } from './xray-archive.js';

const github = z.object({
  tag_name: z.string(),
  draft: z.boolean(),
  prerelease: z.boolean(),
  assets: z.array(z.object({ name: z.string(), digest: z.string().nullish() })),
});
type GithubRelease = z.infer<typeof github>;
type Source = { repository: string; prereleases: boolean };
const cleanVersion = (tag: string) => tag.replace(/^v/, '');
const tagSchema = z.string().refine((t) => versionSchema.safeParse(cleanVersion(t)).success);
export { tagSchema };
// Share one deadline across GitHub requests so large archives have time to arrive,
// while leaving a minute of the proxy timeout for verification and persistence.
const importDeadline = () => AbortSignal.timeout(240_000);
async function readJson(url: string, deadline: AbortSignal): Promise<unknown> {
  const signal = AbortSignal.any([deadline, AbortSignal.timeout(60_000)]);
  const bytes = await fetchBytes(url, 12 * 1024 * 1024, signal);
  return JSON.parse(new TextDecoder().decode(bytes));
}
function githubUrl(repository: string) {
  return 'https://api.github.com/repos/' + repository + '/releases';
}
function files(row: GithubRelease) {
  return CORE_ARCHES.flatMap((arch) => {
    const file = xrayFile(arch);
    const asset = row.assets.find((a) => a.name === file);
    if (!asset) return [];
    const sha = Digest.safeParse(asset.digest?.replace(/^sha256:/, ''));
    return [{ arch, file, sha256: sha.success ? sha.data : null, verified: false, issue: null }];
  });
}
async function sourceFor(catalogId: string): Promise<Source> {
  const entry = await requireXrayEntry(catalogId);
  const policy = await prisma.xrayCatalogPolicy.findUnique({ where: { catalogId } });
  const repository = policy?.repository ?? entry.repository;
  if (entry.source !== 'github' || !repository) throw new CatalogError(409, 'NO_GITHUB_SOURCE');
  return { repository, prereleases: policy?.prereleases ?? false };
}
async function byTag(source: Source, tag: string, deadline: AbortSignal) {
  tagSchema.parse(tag);
  const url = githubUrl(source.repository) + '/tags/' + encodeURIComponent(tag);
  const row = github.parse(await readJson(url, deadline));
  ensure(
    row.tag_name === tag && !row.draft && (!row.prerelease || source.prereleases),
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
        tagSchema.safeParse(r.tag_name).success &&
        files(r).length
      )
        rows.push(r);
    if (batch.length < 100) return rows;
    if (page >= 20) throw new CatalogError(502, 'SOURCE_LIST_TOO_LARGE');
  }
}
export async function xrayUpstream(catalogId: string) {
  const rows = await list(await sourceFor(catalogId), importDeadline());
  return {
    releases: rows
      .filter((r) => compatible(cleanVersion(r.tag_name)))
      .map((r) => ({
        version: cleanVersion(r.tag_name),
        tag: r.tag_name,
        prerelease: r.prerelease,
        assets: files(r).map(({ arch, file }) => ({ arch, file })),
      })),
  };
}
async function transfer(
  catalogId: string,
  source: Source,
  row: GithubRelease,
  arches: CoreArch[],
  deadline: AbortSignal,
  origin: 'manual' | 'auto',
  visibility?: Visibility,
  scanId?: string,
) {
  const version = cleanVersion(row.tag_name);
  ensure(compatible(version), 'VERSION_BLOCKED', 409);
  const current = (await xrayCatalog(catalogId)).releases.find((r) => r.version === version);
  ensure(
    !current ||
      (current.origin !== 'custom' && current.repository?.toLowerCase() === source.repository.toLowerCase()),
    'VERSION_EXISTS',
    409,
  );
  if (current?.origin === 'builtin') {
    if (visibility) await changeXrayVisibility(catalogId, version, visibility);
    return { version, assets: current.assets.filter((a) => arches.includes(a.arch)) };
  }
  const available = files(row);
  const result: XrayAsset[] = [];
  const blobs = new Map<string, Uint8Array>();
  for (const arch of arches) {
    const file = xrayFile(arch);
    const upstream = available.find((f) => f.arch === arch);
    const old = current?.assets.find((a) => a.arch === arch && a.verified);
    if (old) {
      result.push({ ...old, issue: old.sha256 === upstream?.sha256 ? null : 'UPSTREAM_CHANGED' });
      continue;
    }
    const asset: XrayAsset = {
      arch,
      file,
      verified: false,
      sha256: upstream?.sha256 ?? null,
      issue: !upstream ? 'NO_FILES' : null,
    };
    if (!asset.sha256) asset.issue ??= 'MISSING_CHECKSUM';
    else {
      try {
        // Derive the URL from the selected GitHub repository and tag.
        const url =
          'https://github.com/' +
          source.repository +
          '/releases/download/' +
          encodeURIComponent(row.tag_name) +
          '/' +
          file;
        const bytes = await fetchBytes(url, MAX_FILE, deadline);
        await verifyXrayZip(bytes, asset.sha256, arch);
        blobs.set(asset.sha256, bytes);
        asset.verified = true;
      } catch (err) {
        asset.issue = err instanceof CatalogError ? err.message : 'SOURCE_UNAVAILABLE';
      }
    }
    result.push(asset);
  }
  return prisma.$transaction(
    async (db) => {
      await lockXray(catalogId, db);
      const policy = await db.xrayCatalogPolicy.findUniqueOrThrow({ where: { catalogId } });
      ensure(
        policy.repository?.toLowerCase() === source.repository.toLowerCase() &&
          (!scanId || policy.scanId === scanId),
        'SOURCE_CHANGED',
        409,
      );
      const state = await xrayCatalog(catalogId, db);
      const latest = state.releases.find((r) => r.version === version);
      ensure(
        !latest ||
          (latest.origin !== 'custom' &&
            latest.origin !== 'builtin' &&
            latest.repository?.toLowerCase() === source.repository.toLowerCase()),
        'VERSION_EXISTS',
        409,
      );
      if (visibility === 'hidden') ensure(state.recommended !== version, 'DEFAULT_CANNOT_BE_HIDDEN', 409);
      const manifest = new Map((latest?.assets ?? available).map((a) => [a.arch, a as XrayAsset]));
      for (const a of result) {
        const prior = manifest.get(a.arch);
        if (prior?.verified && (!a.verified || a.sha256 !== prior.sha256)) {
          manifest.set(a.arch, { ...prior, issue: 'UPSTREAM_CHANGED' });
          continue;
        }
        manifest.set(a.arch, a);
        if (a.sha256 && blobs.has(a.sha256)) await keepBytes(db, a.sha256, blobs.get(a.sha256)!);
      }
      const intent = visibility ?? latest?.visibility ?? 'auto';
      const keptOrigin = latest && latest.origin !== 'discovered' ? latest.origin : origin;
      await db.xrayCatalogVersion.upsert({
        where: { catalogId_version: { catalogId, version } },
        create: {
          catalogId,
          version,
          tag: row.tag_name,
          repository: source.repository,
          assets: [...manifest.values()],
          visibility: intent,
          origin: keptOrigin,
        },
        update: { assets: [...manifest.values()], origin: keptOrigin, ...(visibility ? { visibility } : {}) },
      });
      return { version, assets: [...manifest.values()].filter((a) => arches.includes(a.arch)) };
    },
    { timeout: 60000 },
  );
}
export async function downloadXray(
  catalogId: string,
  tag: string,
  arches: CoreArch[],
  visibility: Visibility,
) {
  const source = await sourceFor(catalogId);
  const deadline = importDeadline();
  await transfer(catalogId, source, await byTag(source, tag, deadline), arches, deadline, 'manual', visibility);
}
export async function retryXray(catalogId: string, version: string, arch: CoreArch) {
  const row = (await xrayCatalog(catalogId)).releases.find((r) => r.version === version);
  if (!row?.repository || row.origin === 'builtin' || row.origin === 'custom')
    throw new CatalogError(409, 'RELEASE_UNAVAILABLE');
  const source = await sourceFor(catalogId);
  ensure(source.repository.toLowerCase() === row.repository.toLowerCase(), 'SOURCE_CHANGED', 409);
  const deadline = importDeadline();
  const retried = await transfer(
    catalogId,
    source,
    await byTag(source, row.tag, deadline),
    [arch],
    deadline,
    row.origin === 'auto' ? 'auto' : 'manual',
  );
  await prisma.$transaction(async (db) => {
    await lockXray(catalogId, db);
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
export async function setXraySource(catalogId: string, input: z.infer<typeof policyInput>) {
  const entry = await requireXrayEntry(catalogId);
  ensure(entry.source === 'github', 'NO_GITHUB_SOURCE', 409);
  await prisma.$transaction(async (db) => {
    await lockXray(catalogId, db);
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
export async function scanXray(catalogId: string, force: boolean) {
  const scanId = randomUUID();
  const policy = await prisma.$transaction(async (db) => {
    await lockXray(catalogId, db);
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
  const results: XrayRun['releases'] = [];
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
    const rows = (await list(source, deadline)).filter((r) => compatible(cleanVersion(r.tag_name)));
    rows.sort(
      (a, b) =>
        compareCoreVersions(cleanVersion(b.tag_name), cleanVersion(a.tag_name)) ??
        b.tag_name.localeCompare(a.tag_name),
    );
    const existing = (await xrayCatalog(catalogId)).releases;
    // A release discovered before download is a real catalogue row and can be fetched manually later.
    const seen = new Set(existing.map((r) => r.version));
    const fresh = rows
      .filter((r) => !seen.has(cleanVersion(r.tag_name)))
      .map((r) => ({
        catalogId,
        version: cleanVersion(r.tag_name),
        origin: 'discovered',
        visibility: 'auto',
        tag: r.tag_name,
        repository: source.repository,
        assets: files(r),
      }));
    if (fresh.length)
      await prisma.$transaction(async (db) => {
        await lockXray(catalogId, db);
        const active = await db.xrayCatalogPolicy.findUniqueOrThrow({ where: { catalogId } });
        ensure(active.scanId === scanId, 'SOURCE_CHANGED', 409);
        await db.xrayCatalogVersion.createMany({ data: fresh, skipDuplicates: true });
      });
    // Only download the newest candidate for each configured architecture. Earlier verified versions stay valid.
    const wanted = new Map<GithubRelease, CoreArch[]>();
    for (const arch of CORE_ARCHES.filter((a) => policy.arches.includes(a))) {
      const row = rows.find(
        (r) =>
          files(r).some((f) => f.arch === arch) &&
          !existing.some(
            (e) =>
              e.version === cleanVersion(r.tag_name) &&
              (e.visibility === 'hidden' ||
                e.origin === 'custom' ||
                e.repository?.toLowerCase() !== source.repository.toLowerCase()),
          ),
      );
      if (row) wanted.set(row, [...(wanted.get(row) ?? []), arch]);
    }
    for (const [row, arches] of wanted)
      results.push(await transfer(catalogId, source, row, arches, deadline, 'auto', undefined, scanId));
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
export async function scanDueXray() {
  const policies = await prisma.xrayCatalogPolicy.findMany({
    where: { enabled: true },
    select: { catalogId: true },
  });
  const failures: unknown[] = [];
  for (const { catalogId } of policies)
    try {
      await scanXray(catalogId, false);
    } catch (error) {
      failures.push(error);
    }
  if (failures.length) throw new AggregateError(failures, 'Xray catalogue scan failed');
}
