import { createHash } from 'node:crypto';
import { describe, it, expect, vi, beforeEach, afterEach, afterAll } from 'vitest';
import type { FastifyInstance } from 'fastify';
import { buildApp } from '../../app.js';
import { prisma } from '../../prisma.js';
import { cleanDatabase } from '../../../tests/helpers/db.js';
import { registerAndLogin } from '../../../tests/helpers/auth.js';
import * as transport from '../rule-sets/rule-sets.source.js';
import { resolveNodeCatalog } from './catalog.js';
import { scan } from './imports.js';
import { issueBootstrapFileToken } from '../nodes/bootstrap.service.js';

const root = '/api/core-releases/hysteria';
vi.mock(import('../../config.js'), async original => {
  const module = await original();
  return { ...module, config: { ...module.config, PUBLIC_URL: 'https://panel.example.test' } };
});
let app: FastifyInstance;
let headers: { authorization: string };
const sha = (b: Buffer) => createHash('sha256').update(b).digest('hex');
function material(marker: number) {
  const bytes = Buffer.alloc(64);
  bytes.writeUInt32BE(0x7f454c46); bytes[4] = 2; bytes[5] = 1;
  bytes.writeUInt16LE(2, 16); bytes.writeUInt16LE(62, 18); bytes[63] = marker;
  return bytes;
}
function register(meta: object) {
  return app.inject({ method: 'POST', url: root + '/custom', headers, payload: meta });
}
beforeEach(async () => {
  app = await buildApp();
  await cleanDatabase();
  headers = { authorization: 'Bearer ' + await registerAndLogin(app) };
});
afterEach(async () => { vi.restoreAllMocks(); await app.close(); });
afterAll(async () => { await prisma.$disconnect(); });

describe('core release catalogue', () => {
  it('lists every node engine and explains the WEB transport in both languages', async () => {
    for (const lang of ['ru', 'en']) {
      const reply = await app.inject({ url: '/api/core-releases?lang=' + lang, headers });
      expect(reply.statusCode).toBe(200);
      const rows = reply.json<{ id: string; versions: string[]; delivery: string }[]>();
      expect(rows.map(r => r.id).sort()).toEqual(['amneziawg', 'hysteria', 'mieru', 'mtproto', 'naive', 'singbox', 'tproxy-server', 'xray']);
      expect(rows.find(r => r.id === 'amneziawg')?.versions).toHaveLength(2);
      expect(rows.find(r => r.id === 'tproxy-server')?.delivery).toBe(lang === 'ru' ? 'Установка комплекта из исходников' : 'Install the service kit from source');
    }
  });
  it('registers an external address, persists the draft, and sends the node its pinned URL and digest', async () => {
    const bytes = material(1);
    const base = { label: '2.12.4-ice.1', version: '2.12.4', publish: false };
    const asset = { arch: 'amd64', file: 'hysteria', sha256: sha(bytes), url: 'https://github.com/example/core-builds/releases/download/v2.12.4/hysteria' };
    expect((await app.inject({ method: 'GET', url: root })).statusCode).toBe(401);
    expect((await register({ ...base, files: [{ ...asset, sha256: 'invalid' }] })).statusCode).toBe(400);
    const created = await register({ ...base, files: [asset] });
    expect(created.statusCode, created.json().error).toBe(200);
    const id = created.json().id as string;
    expect((await app.inject({ method: 'GET', url: root + '/choices', headers })).json().releases).toHaveLength(0);
    const pub = () => app.inject({ method: 'POST', url: root + '/' + id + '/publish', headers, payload: { revision: 1 } });
    expect((await pub()).statusCode).toBe(200);
    expect((await pub()).statusCode).toBe(409);
    const dto = (await app.inject({ method: 'GET', url: root, headers })).json();
    expect(dto.recommended).toBe('2.12.3');
    expect(dto.releases[0]).toMatchObject({ id, published: true, label: base.label, assets: [{ sha256: asset.sha256 }] });
    const packet = await resolveNodeCatalog({ hysteria: base.label }, ['hysteria']);
    const url = new URL(packet.hysteria!.assets!.amd64!.url!);
    expect(packet.hysteria!.version).toBe(base.version);
    expect(packet.hysteria!.assets!.arm64).toBeUndefined();
    const node = await app.inject({ method: 'POST', url: '/api/nodes', headers,
      payload: { name: 'catalog-test', address: 'catalog-node.test', intendedEngines: ['hysteria'], coreVersions: { hysteria: base.label } } });
    expect(node.statusCode, node.json().error).toBe(201);
    const bootstrap = await app.inject({ method: 'GET', url: '/api/internal/bootstrap/' + node.json().bootstrap.token });
    expect(bootstrap.statusCode).toBe(200);
    const storedNode = await prisma.node.findUniqueOrThrow({ where: { id: node.json().id } });
    const ticket = await issueBootstrapFileToken(storedNode);
    const file = await app.inject({ method: 'POST', url: '/api/nodes/' + storedNode.id + '/bootstrap/payload', headers, payload: { token: ticket.token } });
    expect(file.statusCode).toBe(200);
    for (const encoded of [node.json().payload, bootstrap.body, file.body]) {
      const decoded = JSON.parse(Buffer.from(encoded, 'base64url').toString());
      expect(decoded.coreVersions.hysteria).toEqual(packet.hysteria);
    }
    expect(url.href).toBe(asset.url);
    expect(packet.hysteria!.assets!.amd64!.sha256).toBe(asset.sha256);
    expect(await prisma.coreReleaseBlob.count()).toBe(0);
    expect((await app.inject({ url: '/api/internal/core-files/' + asset.sha256 + '/' + '0'.repeat(64) })).statusCode).toBe(410);
    expect((await app.inject({ method: 'PUT', url: root + '/recommendation', headers, payload: { label: base.label } })).statusCode).toBe(200);
    expect((await resolveNodeCatalog({}, ['hysteria'])).hysteria?.version).toBe(base.version);
  });
  it('requires an external address for an old local build and keeps the same assignment when repaired', async () => {
    const sha256 = 'd'.repeat(64);
    const asset = { arch: 'amd64', file: 'hysteria', sha256, verified: true };
    const old = await prisma.catalogRelease.create({ data: {
      origin: 'custom', engine: 'hysteria', label: 'legacy-ice', version: '2.12.4', published: true, manifest: [asset],
    } });
    await expect(resolveNodeCatalog({ hysteria: old.label }, ['hysteria'])).rejects.toThrow('ARTIFACT_URL_REQUIRED');
    expect((await app.inject({ url: root + '/choices', headers })).json().releases).toHaveLength(0);
    const draft = { id: old.id, revision: old.revision, version: old.version, label: old.label, publish: true };
    const url = 'https://github.com/example/builds/releases/download/test/hysteria';
    expect((await register({ ...draft, files: [{ ...asset, sha256: 'c'.repeat(64), url }] })).statusCode).toBe(409);
    expect((await register({ ...draft, files: [{ ...asset, url }] })).statusCode).toBe(200);
    expect((await resolveNodeCatalog({ hysteria: old.label }, ['hysteria'])).hysteria?.assets?.amd64).toEqual({ file: asset.file, sha256, url });
  });
  it('registers GitHub metadata without fetching binaries and preserves the pinned digest if upstream changes', async () => {
    const bytes = material(5);
    let digest: string | null = null;
    let downloads = 0;
    vi.spyOn(transport, 'fetchPublicHttps').mockImplementation(async raw => {
      if (raw.startsWith('https://api.github.com/')) return Response.json([{ id: 10, tag_name: 'app/v2.12.4', draft: false, prerelease: false,
        assets: [{ name: 'hysteria-linux-amd64', digest, browser_download_url: 'https://release.example/file' }] }]);
      downloads++;
      return new Response(new Uint8Array(bytes));
    });
    await app.inject({ method: 'PUT', url: root + '/source', headers, payload: { enabled: true, autoPublish: true, prereleases: false, intervalHours: 6, repository: 'apernet/hysteria' } });
    await scan(false);
    expect(await prisma.catalogRelease.findFirst()).toMatchObject({ published: false, issue: 'MISSING_CHECKSUM' });
    digest = 'sha256:' + sha(bytes);
    await scan(true);
    const saved = await prisma.catalogRelease.findFirstOrThrow();
    expect(saved).toMatchObject({ published: true, issue: null });
    await scan(true);
    expect(downloads).toBe(0);
    expect(await prisma.coreReleaseBlob.count()).toBe(0);
    digest = 'sha256:' + 'a'.repeat(64);
    await scan(true);
    expect(await prisma.catalogRelease.findUnique({ where: { id: saved.id } })).toMatchObject({ manifest: saved.manifest, issue: 'UPSTREAM_CHANGED' });
  });
  it('rechecks an unfinished older release after a newer one is published and ignores historical entries', async () => {
    const bytes = material(7);
    const sum = 'sha256:' + sha(bytes);
    const row = (id: number, patch: number, digest: string | null) => ({
      id, tag_name: 'app/v2.12.' + patch, draft: false, prerelease: false,
      assets: [{ name: 'hysteria-linux-amd64', digest, browser_download_url: 'https://release.example/file' }],
    });
    let releases = [row(5, 5, null), row(4, 4, sum)];
    vi.spyOn(transport, 'fetchPublicHttps').mockImplementation(async raw =>
      raw.startsWith('https://api.github.com/') ? Response.json(releases) : new Response(new Uint8Array(bytes)));
    await app.inject({ method: 'PUT', url: root + '/source', headers, payload: {
      enabled: true, autoPublish: true, prereleases: false, intervalHours: 6, repository: 'apernet/hysteria',
    } });
    await scan(true);
    releases = [row(6, 6, sum), row(5, 5, null), row(4, 4, sum)];
    await scan(true);
    releases[1] = row(5, 5, sum);
    await scan(true);
    const rows = await prisma.catalogRelease.findMany({ orderBy: { label: 'asc' }, select: { label: true, published: true } });
    expect(rows).toEqual([{ label: '2.12.5', published: true }, { label: '2.12.6', published: true }]);
  });
});
