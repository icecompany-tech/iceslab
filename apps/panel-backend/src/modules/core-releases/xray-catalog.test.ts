import type { FastifyInstance } from 'fastify';
import { beforeEach, afterEach, afterAll, describe, expect, it, vi } from 'vitest';
import type { CoreArch } from '@iceslab/shared';
import { buildApp } from '../../app.js';
import { prisma } from '../../prisma.js';
import { cleanDatabase } from '../../../tests/helpers/db.js';
import { registerAndLogin } from '../../../tests/helpers/auth.js';
import * as transport from '../rule-sets/rule-sets.source.js';
import { managedChoices, resolveXrayAsset, resolveManagedAsset } from './xray-catalog.js';
import { scanDueXray } from './xray-import.js';
import { archiveNames } from './managed-adapters.js';

const xrayFile = (arch: CoreArch) => archiveNames('xray', '', arch)[0]!;
const checksum = (arch: CoreArch) => ({ amd64: 'a', arm64: 'b', armv7: 'c' })[arch].repeat(64);
let app: FastifyInstance;
let headers: { authorization: string };
const root = '/api/core-releases/xray';
const all: CoreArch[] = ['amd64', 'arm64', 'armv7'];
const release = (tag: string, arches: CoreArch[]) => ({
  tag_name: tag,
  prerelease: false,
  draft: false,
  assets: arches.map((arch) => ({ name: xrayFile(arch), digest: 'sha256:' + checksum(arch) })),
});
beforeEach(async () => {
  app = await buildApp();
  await cleanDatabase();
  headers = { authorization: 'Bearer ' + (await registerAndLogin(app)) };
});
afterEach(async () => {
  vi.restoreAllMocks();
  await app.close();
});
afterAll(async () => {
  await prisma.$disconnect();
});

describe('Xray release catalogue', () => {
  it('registers only GitHub metadata and retries an architecture missing its digest', async () => {
    const tag = 'v26.7.28';
    const row = release(tag, all);
    let incomplete = true;
    const reads: string[] = [];
    vi.spyOn(transport, 'fetchPublicHttps').mockImplementation(async (url) => {
      reads.push(url);
      expect(url).toBe('https://api.github.com/repos/XTLS/Xray-core/releases/tags/' + tag);
      return Response.json({ ...row, assets: row.assets.map((a, i) => incomplete && i === 2 ? { ...a, digest: null } : a) });
    });
    expect((await app.inject({ url: root })).statusCode).toBe(401);
    const create = await app.inject({
      method: 'POST',
      url: root + '/download',
      headers,
      payload: { tag, arches: all, visibility: 'auto' },
    });
    expect(create.statusCode, create.body).toBe(200);
    const partial = create.json().releases[0];
    expect(partial.visibleArches).toEqual(['amd64', 'arm64']);
    expect(partial.assets[2].issue).toBe('MISSING_CHECKSUM');
    expect((await app.inject({ url: root + '/choices?arch=armv7', headers })).json().releases).toHaveLength(
      1,
    );
    incomplete = false;
    const retry = await app.inject({
      method: 'POST',
      url: root + '/retry',
      headers,
      payload: { version: '26.7.28', arch: 'armv7' },
    });
    expect(retry.statusCode, retry.body).toBe(200);
    expect(retry.json().releases[0].visibleArches).toEqual(all);
    expect(reads).toHaveLength(2);
    const packet = await resolveXrayAsset('xray', '26.7.28');
    expect(packet.assets?.armv7).toEqual({
      file: xrayFile('armv7'), sha256: checksum('armv7'),
      url: 'https://github.com/XTLS/Xray-core/releases/download/' + tag + '/' + xrayFile('armv7'),
    });
    expect(await prisma.coreReleaseBlob.count()).toBe(0);
    const put = (path: string, payload: Record<string, string>) =>
      app.inject({ method: 'PUT', url: root + path, headers, payload });
    expect((await put('/visibility', { version: '26.3.27', visibility: 'hidden' })).statusCode).toBe(409);
    expect((await put('/recommendation', { version: '26.7.28' })).statusCode).toBe(200);
    expect((await put('/visibility', { version: '26.3.27', visibility: 'hidden' })).statusCode).toBe(200);
    expect((await resolveXrayAsset('xray', '26.3.27')).assets?.amd64?.sha256).toHaveLength(64);
    expect((await app.inject({ url: root + '/choices', headers })).json().releases).toHaveLength(1);
  });
  it('discovers compatible releases, respects the interval, manual settings and immutable verified hashes', async () => {
    let rows = [release('v26.9.8', all), release('v26.7.28', ['amd64', 'arm64']), release('v26.2.6', all)];
    const reads: string[] = [];
    vi.spyOn(transport, 'fetchPublicHttps').mockImplementation(async (url) => {
      reads.push(url);
      expect(new URL(url).hostname).toBe('api.github.com');
      return Response.json(rows);
    });
    expect(
      (
        await app.inject({
          method: 'PUT',
          url: root + '/source',
          headers,
          payload: {
            repository: 'XTLS/Xray-core',
            enabled: true,
            prereleases: false,
            arches: all,
            intervalHours: 6,
          },
        })
      ).statusCode,
    ).toBe(200);
    await scanDueXray();
    const got = (await app.inject({ url: root, headers })).json();
    expect(got.recommended).toBe('26.3.27');
    expect(got.releases.map((r: { version: string }) => r.version)).toEqual(['26.7.28', '26.3.27', '26.2.6']);
    expect(got.releases[0].visibleArches).toEqual(['amd64', 'arm64']);
    expect(got.releases[2].visibleArches).toEqual(['armv7']);
    expect(got.lastRun.releases).toHaveLength(2);
    const n = reads.length;
    await scanDueXray();
    expect(reads).toHaveLength(n);
    rows = [release('v26.7.28', ['amd64', 'arm64'])];
    rows[0]!.assets[0]!.digest = 'sha256:' + 'e'.repeat(64);
    const scan = await app.inject({ method: 'POST', url: root + '/scan', headers, payload: {} });
    expect(scan.statusCode, scan.body).toBe(200);
    expect(scan.json().releases[0].assets[0]).toMatchObject({
      sha256: checksum('amd64'),
      verified: false,
      issue: 'UPSTREAM_CHANGED',
    });
    expect(scan.json().lastRun.releases).toHaveLength(1);
    expect(scan.json().lastRun.releases[0].assets[0]).toMatchObject({
      arch: 'amd64',
      issue: 'UPSTREAM_CHANGED',
    });
  });
  it('registers a sing-box GitHub asset by link and finds sing-box in a mixed repository', async () => {
    const repository = 'icecompany-tech/core-builds';
    const url = 'https://github.com/' + repository;
    const version = '1.13.15';
    const tag = 'core-singbox-v' + version;
    const files = (['amd64', 'arm64'] as const).map((arch) => ({
      name: archiveNames('singbox', version, arch)[0]!, digest: 'sha256:' + checksum(arch),
    }));
    const release = { tag_name: tag, draft: false, prerelease: false, assets: files };
    const unrelated = { ...release, tag_name: 'core-example-v2.0.0' };
    const api = 'https://api.github.com/repos/' + repository + '/releases';
    const reads: string[] = [];
    vi.spyOn(transport, 'fetchPublicHttps').mockImplementation(async (endpoint) => {
      reads.push(endpoint);
      if (endpoint === api + '/tags/' + tag) return Response.json(release);
      if (endpoint === api + '/latest') return Response.json(unrelated);
      if (endpoint === api + '?per_page=100&page=1') return Response.json([unrelated, release]);
      throw new Error('Unexpected request ' + endpoint);
    });
    const add = (releaseUrl: string) => app.inject({ method: 'POST',
      url: '/api/core-releases/singbox/download', headers, payload: { releaseUrl } });
    const fileUrl = url + '/releases/download/' + tag + '/' + files[1]!.name;
    expect((await add(fileUrl)).json().importResult.assets.map((asset: { arch: string }) => asset.arch)).toEqual(['arm64']);
    expect((await resolveManagedAsset('singbox', version)).assets?.arm64?.url).toBe(fileUrl);
    expect((await add(url)).json().importResult.assets).toHaveLength(2);
    expect(reads).toEqual([api + '/tags/' + tag, api + '/latest', api + '?per_page=100&page=1']);
    expect(await prisma.coreReleaseBlob.count()).toBe(0);
  });

  it.each(['xray', 'singbox'] as const)('relinks an old local %s build with its original checksum', async (adapter) => {
    const version = adapter === 'xray' ? '26.3.27' : '1.13.14';
    const file = archiveNames(adapter, version, 'amd64')[0]!;
    const sha256 = checksum('amd64');
    const entry = await prisma.coreCatalogEntry.create({
      data: { name: 'Local build', nameKey: 'local build', adapter, source: 'custom' },
    });
    await prisma.xrayCatalogPolicy.create({ data: { catalogId: entry.id, recommended: version } });
    await prisma.xrayCatalogVersion.create({ data: {
      catalogId: entry.id, version, tag: 'v' + version, origin: 'custom', visibility: 'always',
      assets: [{ arch: 'amd64', file, verified: true, sha256, issue: null }],
    } });
    expect((await managedChoices(entry.id, 'amd64')).releases).toHaveLength(0);
    await expect(resolveManagedAsset(entry.id, version)).rejects.toThrow('RELEASE_UNAVAILABLE');
    const url = 'https://github.com/example/releases/releases/download/fork-1/' + file;
    const payload = { version, arch: 'amd64', url, sha256, visibility: 'always' };
    const add = (changes = {}) => app.inject({ method: 'POST',
      url: '/api/core-releases/' + entry.id + '/custom', headers, payload: { ...payload, ...changes } });
    expect((await add({ url: 'https://example.com/archive.zip' })).statusCode).toBe(400);
    expect((await add({ sha256: 'f'.repeat(64) })).json().error).toBe('IMMUTABLE_ARTIFACT');
    expect((await add()).statusCode).toBe(200);
    expect((await resolveManagedAsset(entry.id, version)).assets?.amd64).toEqual({ file, url, sha256 });
    expect((await managedChoices(entry.id, 'amd64')).releases[0]?.label).toBe(entry.id + '@' + version);
    expect((await resolveManagedAsset(adapter, version)).assets?.amd64?.sha256).not.toBe(sha256);
    const other = adapter === 'xray' ? 'singbox' : 'xray';
    await expect(resolveManagedAsset(entry.id, version, prisma, other)).rejects.toThrow('CATALOG_NOT_FOUND');
    expect(await prisma.coreReleaseBlob.count()).toBe(0);
  });

  it('reconstructs the external URL for an older registered GitHub release', async () => {
    await prisma.xrayCatalogPolicy.create({ data: { catalogId: 'xray', repository: 'XTLS/Xray-core' } });
    await prisma.xrayCatalogVersion.create({ data: {
      catalogId: 'xray', version: '26.7.28', tag: 'v26.7.28', origin: 'manual', visibility: 'always',
      repository: 'XTLS/Xray-core',
      assets: [{ arch: 'amd64', file: xrayFile('amd64'), verified: true, sha256: checksum('amd64'), issue: null }],
    } });
    expect((await resolveXrayAsset('xray', '26.7.28')).assets?.amd64?.url)
      .toBe('https://github.com/XTLS/Xray-core/releases/download/v26.7.28/' + xrayFile('amd64'));
  });
});
