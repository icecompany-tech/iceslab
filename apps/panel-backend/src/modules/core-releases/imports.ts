import { randomUUID } from 'node:crypto';
import { z } from 'zod';
import { prisma } from '../../prisma.js';
import { fetchPublicHttps } from '../rule-sets/rule-sets.source.js';
import { readBoundedBytes } from '../../lib/util/guarded-fetch.js';
import { allowed, CatalogError, Digest, ENGINE, ensure, native, source, Version, type AssetMeta, Asset } from './catalog.js';

import { githubAssetUrl } from './artifact-url.js';

const Item = z.object({
  id: z.number().int(), tag_name: z.string(), draft: z.boolean(), prerelease: z.boolean(),
  assets: z.array(z.object({ name: z.string(), digest: z.string().nullish() })),
});
const archFiles = native.releases[0]!.assets!;
function checkMetadataEndpoint(raw: string) {
  const url = new URL(raw);
  // GitHub can redirect a renamed repository to its numeric API path.
  const path = /^\/(?:repos\/[a-z0-9-]+\/[a-z0-9._-]+|repositories\/\d+)\/releases(?:\/(?:latest|\d+|tags\/[^/]+))?$/i;
  if (url.origin !== 'https://api.github.com' || url.username || url.password || !path.test(url.pathname))
    throw new CatalogError(400, 'INVALID_RELEASE_SOURCE');
}

export async function readGithubJson(
  url: string, limit: number, signal = AbortSignal.timeout(60_000), notFoundCode?: string,
): Promise<unknown> {
  checkMetadataEndpoint(url);
  try {
    const res = await fetchPublicHttps(url, { signal, headers: { Accept: 'application/vnd.github+json' } }, checkMetadataEndpoint);
    if (!res.ok) {
      await res.body?.cancel();
      if (res.status === 404 && notFoundCode) throw new CatalogError(404, notFoundCode);
      throw new CatalogError(502, 'SOURCE_UNAVAILABLE');
    }
    return JSON.parse(new TextDecoder().decode(await readBoundedBytes(res, limit)));
  } catch (error) {
    if (error instanceof CatalogError) throw error;
    throw new CatalogError(502, 'SOURCE_UNAVAILABLE');
  }
}
async function* releasesToCheck(settings: Awaited<ReturnType<typeof source>>) {
  const endpoint = 'https://api.github.com/repos/' + settings.repository + '/releases';
  const read = async (url: string) => readGithubJson(url, 4 * 1024 * 1024);
  const eligible = (row: z.infer<typeof Item>) => !row.draft && (!row.prerelease || settings.prereleases)
    && Version.safeParse(row.tag_name.replace(/^(?:app\/)?v/, '')).success;
  const tracked = await prisma.catalogRelease.findMany({
    where: { engine: ENGINE, repository: { equals: settings.repository, mode: 'insensitive' }, origin: 'github' },
    select: { sourceKey: true, issue: true, published: true },
  });
  const known = new Set(tracked.map(r => r.sourceKey?.split('/').pop()));
  const pending = new Set(tracked.filter(r => !r.published && r.issue).map(r => r.sourceKey?.split('/').pop()));
  let discover = true;
  for (let page = 1; discover; page++) {
    const rows = Item.array().parse(await read(endpoint + '?per_page=30&page=' + page));
    for (const row of rows) {
      if (!eligible(row)) continue;
      const id = String(row.id);
      pending.delete(id);
      if (discover || known.has(id)) yield row;
      if (!settings.checkedAt || known.has(id) || native.releases.some(r => r.tag === row.tag_name)) discover = false;
    }
    if (rows.length < 30) break;
  }
  // GitHub may finish uploading a checksum after newer releases push a draft off the first page.
  for (const id of pending) {
    if (!id || !/^\d+$/.test(id)) continue;
    let row: z.infer<typeof Item>;
    try { row = Item.parse(await read(endpoint + '/' + id)); }
    catch { continue; } // Leave its recorded issue visible and retry on the next scan.
    if (String(row.id) === id && eligible(row)) yield row;
  }
}

export async function scan(force: boolean) {
  const settings = await source();
  const now = new Date();
  if (!force && (!settings.enabled || (settings.checkedAt && +now - +settings.checkedAt < settings.intervalHours * 3600000))) return;
  const scanId = randomUUID();
  const lease = await prisma.coreReleaseSource.updateMany({
    where: { engine: ENGINE, OR: [{ leaseUntil: null }, { leaseUntil: { lt: now } }] },
    data: { scanId, leaseUntil: new Date(+now + 600000) },
  });
  if (!lease.count) { if (force) throw new CatalogError(409, 'SCAN_RUNNING'); return; }
  try {
    for await (const row of releasesToCheck(settings)) {
      const version = row.tag_name.replace(/^(?:app\/)?v/, '');
      const sourceKey = settings.repository.toLowerCase() + '/' + row.id;
      const old = await prisma.catalogRelease.findUnique({ where: { sourceKey } });
      const meta: AssetMeta[] = [];
      for (const [arch, pattern] of Object.entries(archFiles)) {
        const found = row.assets.find(a => a.name === pattern.file);
        if (!found) continue;
        const sum = Digest.safeParse(found.digest?.replace(/^sha256:/, ''));
        meta.push(Asset.parse({ arch, file: found.name, sha256: sum.success ? sum.data : null, verified: sum.success,
          url: githubAssetUrl(settings.repository, row.tag_name, found.name) }));
      }
      const previous = old ? Asset.array().parse(old.manifest) : [];
      const sameFiles = old && old.version === version && meta.length === previous.length &&
        meta.every((m, i) => m.sha256 === previous[i]?.sha256 && m.file === previous[i]?.file);
      if (old?.published) {
        const issue = sameFiles ? null : 'UPSTREAM_CHANGED';
        if (old.issue !== issue) await prisma.catalogRelease.update({ where: { id: old.id }, data: { issue } });
      } else if (!native.releases.some(r => r.version === version)) {
        const issue = !allowed(version) ? 'VERSION_BLOCKED' : !meta.length ? 'NO_FILES' :
          meta.some(asset => !asset.sha256) ? 'MISSING_CHECKSUM' : null;
        if (old && sameFiles && old.issue === issue && !(settings.autoPublish && !issue)) continue;
        await prisma.$transaction(async tx => {
          const held = await tx.coreReleaseSource.updateMany({ where: { engine: ENGINE, scanId }, data: { leaseUntil: new Date(Date.now() + 600000) } });
          ensure(held.count, 'SOURCE_CHANGED', 409);
          const data = { manifest: meta, issue, published: settings.autoPublish && !issue };
          if (old) {
            await tx.catalogRelease.updateMany({ where: { id: old.id, revision: old.revision, published: false }, data: { ...data, revision: { increment: 1 } } });
          } else {
            // A locally named build can legitimately report this same upstream version.
            const taken = await tx.catalogRelease.findUnique({ where: { engine_label: { engine: ENGINE, label: version } }, select: { id: true } });
            const label = taken ? 'github-' + row.id : version;
            await tx.catalogRelease.create({ data: { ...data, engine: ENGINE, origin: 'github', sourceKey, label,
              version, tag: row.tag_name, repository: settings.repository } });
          }
        }, { timeout: 60000 });
      }
    }
    await prisma.coreReleaseSource.updateMany({ where: { engine: ENGINE, scanId }, data: { checkedAt: now, lastError: null } });
  } catch (err) {
    await prisma.coreReleaseSource.updateMany({ where: { engine: ENGINE, scanId }, data: { lastError: 'IMPORT_FAILED' } });
    throw err;
  } finally {
    await prisma.coreReleaseSource.updateMany({ where: { engine: ENGINE, scanId }, data: { leaseUntil: null, scanId: null } });
  }
}
