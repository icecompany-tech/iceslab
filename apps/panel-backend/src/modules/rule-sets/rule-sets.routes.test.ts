import { afterAll, afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { FastifyInstance } from 'fastify';
import { randomBytes } from 'node:crypto';
import * as http from 'undici';
import { buildApp } from '../../app.js';
import { prisma } from '../../prisma.js';
import { closeRedis } from '../../lib/infra/redis.js';
import { registerAndLogin } from '../../../tests/helpers/auth.js';
import { cleanDatabase } from '../../../tests/helpers/db.js';
import { nodeGeoFor } from '../geo-sets/geo-push.js';
import { geositeRuleSet, parseGeoDat } from '../geo-sets/geo-dat.js';
import { applyInboundsRequestForNode } from '../inbounds/inbounds.queue.js';
import { geoSetsQueue, queueDueUrlFetches } from '../geo-sets/geo-sets.queue.js';

vi.mock(import('undici'), async (original) => {
  const http = await original();
  return { ...http, fetch: vi.fn(http.fetch) };
});

let app: FastifyInstance;
let token: string;
beforeEach(async () => {
  await cleanDatabase();
  app = await buildApp();
  token = await registerAndLogin(app);
});
afterEach(async () => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await app.close();
});
afterAll(async () => { await geoSetsQueue.close(); await prisma.$disconnect(); await closeRedis(); });

const call = (method: 'GET' | 'POST' | 'PUT' | 'DELETE', url: string, payload?: object, auth = token) =>
  app.inject({ method, url, headers: { authorization: 'Bearer ' + auth }, payload });
const base = '/api/rule-sets';
const domain = { name: 'Офис', kind: 'domain', source: 'manual', entries: ['full:one.example'] };

describe('editable rule lists', () => {
  it('shares a stable reference with node routing and DNS, publishing the changed file on the existing push path', async () => {
    const created = await call('POST', base, domain);
    expect(created.statusCode, created.body).toBe(201);
    const { id, reference: ref } = created.json();
    const url = base + '/' + id;
    expect((await call('POST', base, domain)).statusCode).toBe(409);
    const n = await prisma.node.create({ data: {
      name: 'list-node', address: 'list.example', protocol: 'xray', heartbeatSecret: randomBytes(32),
    } });
    const dnsUrl = '/api/nodes/' + n.id + '/dns';
    const dns = { servers: [{ address: '192.0.2.1', domains: [ref], expectIps: ['198.51.100.0/24'], skipFallback: true }], queryStrategy: 'UseIPv4', disableCache: true };
    expect((await call('PUT', dnsUrl, { dns })).statusCode).toBe(200);
    expect((await applyInboundsRequestForNode(n.id))?.dns).toEqual(dns);
    const first = (await nodeGeoFor(n.id, { pinMissing: true }))!.files[0]!;
    const use = { kind: 'node-dns', id: n.id, name: n.name };
    expect((await call('GET', url)).json().uses).toEqual([use]);
    expect((await call('DELETE', url)).json()).toMatchObject({ error: 'RULE_SET_IN_USE', uses: [use] });
    expect((await call('PUT', url, { ...domain, kind: 'ip', entries: ['192.0.2.2'] })).statusCode).toBe(409);
    const edited = await call('PUT', url, { ...domain, name: 'Переименован', entries: ['domain:two.example', 'full:one.example'], expectedRevision: 1 });
    expect(edited.json()).toMatchObject({ revision: 2, reference: ref, count: 2 });
    const next = (await nodeGeoFor(n.id, { pinMissing: true }))!.files[0]!;
    expect(next.sha256).not.toBe(first.sha256);
    const blob = await prisma.geoBlob.findUniqueOrThrow({ where: { sha256: next.sha256 } });
    expect(geositeRuleSet(blob.data, parseGeoDat(blob.data, 'geosite'), 'list').rules).toEqual([{ domain_suffix: ['.two.example'], domain: ['one.example', 'two.example'] }]);
    expect((await call('PUT', url, { ...domain, expectedRevision: 1 })).statusCode).toBe(409);
    expect((await call('GET', '/api/geo-sets/' + id)).statusCode).toBe(404);
    expect((await call('GET', '/api/geo-sets')).json().geoSets).toHaveLength(2);
    for (const invalid of [{ address: 'not an IP' }, { address: '1.1.1.1', expectIps: ['domain:bad.example'] }]) {
      expect((await call('PUT', dnsUrl, { dns: { servers: [invalid] } })).statusCode).toBe(400);
    }
    expect((await call('GET', '/api/nodes/' + n.id)).json().dns).toEqual(dns);
    expect((await call('PUT', dnsUrl, { dns: null })).statusCode).toBe(200);
    expect((await call('DELETE', url)).statusCode).toBe(204);
    expect((await call('GET', base)).json().ruleSets).toEqual([]);
    expect((await call('PUT', dnsUrl, { dns })).statusCode).toBe(409);
    expect(await prisma.geoBlob.count()).toBe(0);
  });

  it('waits for an uncommitted reference before deciding whether delete can proceed', async () => {
    const list = (await call('POST', base, domain)).json();
    let release!: () => void;
    let inserted!: () => void;
    const held = new Promise<void>(r => { release = r; });
    const ready = new Promise<void>(r => { inserted = r; });
    const creating = prisma.$transaction(async tx => {
      await tx.routingPreset.create({ data: {
        name: 'Concurrent', rules: [{ match: [list.reference], action: 'direct', note: '' }],
      } });
      inserted();
      await held;
    }, { timeout: 15000 });
    await ready;
    const deleting = call('DELETE', base + '/' + list.id).then(r => r.statusCode);
    try {
      await expect.poll(async () => {
        const rows = await prisma.$queryRaw<{ waiting: boolean }[]>`SELECT EXISTS (
          SELECT FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'
          AND query LIKE '%FROM geo_sets%FOR UPDATE%'
        ) AS waiting`;
        return rows[0]?.waiting;
      }, { timeout: 7000 }).toBe(true);
    } finally {
      release();
      await creating;
    }
    expect(await deleting).toBe(409);
    expect((await call('GET', base + '/' + list.id)).json().uses[0].name).toBe('Concurrent');
  });

  it('expands assigned squad presets into subscriber files and keeps dependent lists on delete', async () => {
    const list = (await call('POST', base, domain)).json();
    const preset = await call('POST', '/api/routing-presets', {
      name: 'List device rules', rules: [{ action: 'block', match: [list.reference] }],
    });
    expect(preset.statusCode, preset.body).toBe(201);
    const presetId = preset.json().id;
    const profileResponse = await call('POST', '/api/profiles', { name: 'list-test', protocol: 'hysteria', config: {} });
    expect(profileResponse.statusCode, profileResponse.json().message).toBe(201);
    const profile = profileResponse.json();
    const node = await call('POST', '/api/nodes', { name: 'device-list-node', address: 'device.example', protocol: 'hysteria' });
    expect(node.statusCode, node.json().message).toBe(201);
    const binding = await call('POST', '/api/bindings', { profileId: profile.id, nodeId: node.json().id, port: 443 });
    expect(binding.statusCode, binding.json().message).toBe(201);
    const squad = await call('POST', '/api/squads', { name: 'List squad', customRoutingPresetId: presetId, profileIds: [profile.id] });
    expect(squad.statusCode).toBe(201);
    const user = await call('POST', '/api/users', { username: 'list-subject', groupIds: [squad.json().id] });
    expect(user.statusCode).toBe(201);
    const subscription = '/sub/' + user.json().subscriptionToken + '?format=singbox';
    const client = await app.inject({ url: subscription });
    expect(client.statusCode).toBe(200);
    expect(client.body).toContain('one.example');
    expect(client.body).not.toContain(list.reference);
    const inUse = await call('DELETE', base + '/' + list.id);
    expect(inUse.json().uses.map((r: { kind: string }) => r.kind).sort()).toEqual(['routing-preset', 'squad']);
    expect((await call('PUT', base + '/' + list.id, { ...domain, entries: ['domain:updated.example'] })).statusCode).toBe(200);
    const updated = await app.inject({ url: subscription });
    expect(updated.statusCode).toBe(200);
    expect(updated.body).toContain('updated.example');
    expect(updated.body).not.toContain('one.example');
  });

  it('rejects malformed entries by line and enforces API-token permissions', async () => {
    expect((await app.inject({ method: 'GET', url: base })).statusCode).toBe(401);
    const apiToken = await call('POST', '/api/api-tokens', { name: 'read-lists', scopes: ['rule-sets:read'] });
    expect(apiToken.statusCode, apiToken.body).toBe(201);
    const read = apiToken.json().token;
    expect((await call('GET', base, undefined, read)).statusCode).toBe(200);
    expect((await call('POST', base, domain, read)).statusCode).toBe(403);
    for (const bad of ['192.0.2.1/90', '2001:db8::/129', '192.0.2.1/3/1']) {
      const attempt = await call('POST', base, { ...domain, kind: 'ip', entries: ['2001:db8::/48', bad] });
      expect(attempt.json()).toMatchObject({ error: 'RULE_SET_INVALID', field: 'entries', line: 2 });
    }
    const ok = await call('POST', base, { ...domain, kind: 'ip', entries: ['2001:db8::/48', '198.51.100.1'] });
    expect(ok.json()).toMatchObject({ kind: 'ip', count: 2, reference: expect.stringMatching(/^ext-ip:/) });
  });

  it('refreshes a text source, keeps the verified entries on errors and discards downloads overtaken by a save', async () => {
    const remote = { ...domain, source: 'url', url: 'https://lists.example/office', refreshHours: 2 };
    const { id } = (await call('POST', base, remote)).json();
    const url = base + '/' + id;
    const mock = vi.mocked(http.fetch).mockResolvedValueOnce(new http.Response('domain:first.example\nfull:second.example\n'));
    const result = await call('POST', url + '/refresh');
    expect(result.statusCode, result.body).toBe(200);
    expect(result.json()).toMatchObject({ count: 2, revision: 2, lastError: null });
    const queue = vi.spyOn(geoSetsQueue, 'add').mockResolvedValue({} as never);
    expect(await queueDueUrlFetches()).toBe(0);
    expect(await queueDueUrlFetches(new Date(Date.now() + 3 * 3600000))).toBe(1);
    expect(queue).toHaveBeenCalledWith('refreshRuleSet', { setId: id }, { jobId: 'rule-' + id });
    mock.mockResolvedValueOnce(new http.Response('', { status: 404 }));
    expect((await call('POST', url + '/refresh')).statusCode).toBe(502);
    expect((await call('GET', url)).json()).toMatchObject({ count: 2, lastError: 'List source returned HTTP 404' });
    let resolve!: (r: http.Response) => void;
    let started!: () => void;
    const waiting = new Promise<void>(r => { started = r; });
    mock.mockImplementationOnce(() => { started(); return new Promise<http.Response>(r => { resolve = r; }); });
    const pending = call('POST', url + '/refresh').then(r => r.statusCode);
    await waiting;
    expect((await call('PUT', url, domain)).statusCode).toBe(200);
    resolve(new http.Response('full:stale.example'));
    expect(await pending).toBe(409);
    expect((await call('GET', url)).json().entries).toEqual(domain.entries);
  });
});
