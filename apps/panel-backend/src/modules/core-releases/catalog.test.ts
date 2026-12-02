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
function upload(bytes: Buffer, meta: object) {
  const boundary = 'catalog-test-data';
  const data = Buffer.concat([Buffer.from('--' + boundary + '\r\nContent-Disposition: form-data; name="metadata"\r\n\r\n' + JSON.stringify(meta) +
    '\r\n--' + boundary + '\r\nContent-Disposition: form-data; name="amd64"; filename="hysteria"\r\nContent-Type: application/octet-stream\r\n\r\n'),
    bytes, Buffer.from('\r\n--' + boundary + '--\r\n')]);
  return app.inject({ method: 'POST', url: root + '/custom', headers: { ...headers, 'content-type': 'multipart/form-data; boundary=' + boundary }, payload: data });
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
      expect(rows.find(r => r.id === 'tproxy-server')?.delivery).toMatch(/недоступна|not available/);
    }
  });
  it('verifies bytes before publication, persists a draft, and issues the exact selected artifact', async () => {
    const bytes = material(1);
    const base = { label: '2.12.4-ice.1', version: '2.12.4', publish: false };
    const asset = { arch: 'amd64', file: 'hysteria', sha256: sha(bytes) };
    expect((await app.inject({ method: 'GET', url: root })).statusCode).toBe(401);
    expect((await upload(bytes, { ...base, files: [{ ...asset, sha256: 'f'.repeat(64) }] })).statusCode).toBe(400);
    const created = await upload(bytes, { ...base, files: [asset] });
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
    expect((await app.inject({ method: 'GET', url: url.pathname })).rawPayload.equals(bytes)).toBe(true);
    expect((await app.inject({ method: 'GET', url: url.pathname.slice(0, -64) + '0'.repeat(64) })).statusCode).toBe(404);
    expect((await app.inject({ method: 'PUT', url: root + '/recommendation', headers, payload: { label: base.label } })).statusCode).toBe(200);
    expect((await resolveNodeCatalog({}, ['hysteria'])).hysteria?.version).toBe(base.version);
  });
  it('checks GitHub files once, detects a replaced upstream, and leaves the published version immutable', async () => {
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
    expect(downloads).toBe(1);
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
