import { createHash } from 'node:crypto';
import { crc32 } from 'node:zlib';
import type { FastifyInstance } from 'fastify';
import { beforeEach, afterEach, afterAll, describe, expect, it, vi } from 'vitest';
import type { CoreArch } from '@iceslab/shared';
import { buildApp } from '../../app.js';
import { prisma } from '../../prisma.js';
import { cleanDatabase } from '../../../tests/helpers/db.js';
import { registerAndLogin } from '../../../tests/helpers/auth.js';
import * as transport from '../rule-sets/rule-sets.source.js';
import { resolveXrayAsset, saveXrayUpload } from './xray-catalog.js';
import { scanDueXray } from './xray-import.js';
import { verifyXrayZip, xrayFile } from './xray-archive.js';

vi.mock(import('../../config.js'), async (original) => {
  const mod = await original();
  return { ...mod, config: { ...mod.config, PUBLIC_URL: 'https://panel.example.test' } };
});
const sha = (data: Buffer) => createHash('sha256').update(data).digest('hex');
function zip(arch: CoreArch, marker = 0) {
  const data = Buffer.alloc(64);
  data.writeUInt32BE(0x7f454c46);
  data[4] = arch === 'armv7' ? 1 : 2;
  data[5] = 1;
  data.writeUInt16LE(2, 16);
  data.writeUInt16LE({ amd64: 62, arm64: 183, armv7: 40 }[arch], 18);
  data[63] = marker;
  const name = Buffer.from('xray');
  const local = Buffer.alloc(30);
  local.writeUInt32LE(0x04034b50);
  local.writeUInt32LE(crc32(data), 14);
  local.writeUInt32LE(data.length, 18);
  local.writeUInt32LE(data.length, 22);
  local.writeUInt16LE(name.length, 26);
  const entry = Buffer.alloc(46);
  entry.writeUInt32LE(0x02014b50);
  entry.writeUInt32LE(crc32(data), 16);
  entry.writeUInt32LE(data.length, 20);
  entry.writeUInt32LE(data.length, 24);
  entry.writeUInt16LE(name.length, 28);
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50);
  end.writeUInt16LE(1, 8);
  end.writeUInt16LE(1, 10);
  end.writeUInt32LE(entry.length + name.length, 12);
  end.writeUInt32LE(local.length + name.length + data.length, 16);
  return Buffer.concat([local, name, data, entry, name, end]);
}
let app: FastifyInstance;
let headers: { authorization: string };
const root = '/api/core-releases/xray';
const all: CoreArch[] = ['amd64', 'arm64', 'armv7'];
const release = (tag: string, arches: CoreArch[]) => ({
  tag_name: tag,
  prerelease: false,
  draft: false,
  assets: arches.map((arch) => ({ name: xrayFile(arch), digest: 'sha256:' + sha(zip(arch)) })),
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
  it('keeps validated files on partial failure and retries only the selected architecture', async () => {
    const tag = 'v26.7.28';
    const row = release(tag, all);
    const reads: CoreArch[] = [];
    const timeout = vi.spyOn(AbortSignal, 'timeout');
    const downloadSignals: Array<AbortSignal | null | undefined> = [];
    let wrong = true;
    vi.spyOn(transport, 'fetchPublicHttps').mockImplementation(async (url, options) => {
      if (url.includes('/releases/tags/')) return Response.json(row);
      const arch = all.find((a) => url.endsWith('/' + xrayFile(a)))!;
      reads.push(arch);
      downloadSignals.push(options.signal);
      return new Response(new Uint8Array(zip(arch, wrong && arch === 'armv7' ? 1 : 0)));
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
    expect(partial.assets[2].issue).toBe('CHECKSUM_MISMATCH');
    expect((await app.inject({ url: root + '/choices?arch=armv7', headers })).json().releases).toHaveLength(
      1,
    );
    wrong = false;
    const retry = await app.inject({
      method: 'POST',
      url: root + '/retry',
      headers,
      payload: { version: '26.7.28', arch: 'armv7' },
    });
    expect(retry.statusCode, retry.body).toBe(200);
    expect(retry.json().releases[0].visibleArches).toEqual(all);
    expect(reads).toEqual([...all, 'armv7']);
    // All files in one operator action have one budget, independent of metadata timeouts.
    const longBudgets = timeout.mock.calls.flatMap(([ms], index) =>
      ms > 60_000 && ms < 300_000 ? [timeout.mock.results[index]!.value] : [],
    );
    expect(longBudgets).toHaveLength(2);
    expect(downloadSignals).toEqual([longBudgets[0], longBudgets[0], longBudgets[0], longBudgets[1]]);
    expect(longBudgets[0]).not.toBe(longBudgets[1]);
    const packet = await resolveXrayAsset('xray', '26.7.28');
    const artifact = await app.inject({ url: new URL(packet.assets!.armv7!.url!).pathname });
    expect(artifact.rawPayload.equals(zip('armv7'))).toBe(true);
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
      if (url.includes('api.github.com')) return Response.json(rows);
      const arch = all.find((a) => url.endsWith('/' + xrayFile(a)))!;
      return new Response(new Uint8Array(zip(arch)));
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
      sha256: sha(zip('amd64')),
      verified: true,
      issue: 'UPSTREAM_CHANGED',
    });
    expect(scan.json().lastRun.releases).toHaveLength(1);
    expect(scan.json().lastRun.releases[0].assets[0]).toMatchObject({
      arch: 'amd64',
      issue: 'UPSTREAM_CHANGED',
    });
  });
  it('isolates custom catalogue versions and checks archive contents as well as the SHA', async () => {
    const create = await prisma.coreCatalogEntry.create({
      data: { name: 'Xray test', nameKey: 'xray test', adapter: 'xray', source: 'custom' },
    });
    const archive = zip('amd64');
    const files = [{ arch: 'amd64' as const, sha256: sha(archive), bytes: archive }];
    await expect(verifyXrayZip(archive, sha(archive), 'arm64')).rejects.toThrow('WRONG_BINARY_ARCH');
    const text = Buffer.from('not a zip');
    await expect(verifyXrayZip(text, sha(text), 'amd64')).rejects.toThrow('INVALID_ZIP');
    const state = await saveXrayUpload(create.id, '26.3.27', files, 'always');
    expect(state.recommended).toBeNull();
    expect(state.releases).toHaveLength(1);
    expect((await resolveXrayAsset(create.id, '26.3.27')).assets!.amd64!.sha256).toBe(sha(archive));
    expect((await resolveXrayAsset('xray', '26.3.27')).assets!.amd64!.sha256).not.toBe(sha(archive));
    const changed = zip('amd64', 1);
    await expect(
      saveXrayUpload(
        create.id,
        '26.3.27',
        [{ ...files[0]!, sha256: sha(changed), bytes: changed }],
        'always',
      ),
    ).rejects.toThrow('IMMUTABLE_ARTIFACT');
    await expect(saveXrayUpload(create.id, '26.9.8', files, 'always')).rejects.toThrow('VERSION_BLOCKED');
  });
});
