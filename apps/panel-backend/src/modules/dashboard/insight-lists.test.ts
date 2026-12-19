import { randomUUID } from 'node:crypto';
import { afterAll, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';
import type { FastifyInstance } from 'fastify';
import { buildApp } from '../../app.js';
import { config } from '../../config.js';
import { prisma } from '../../prisma.js';
import { closeRedis } from '../../lib/infra/redis.js';
import { cleanDatabase } from '../../../tests/helpers/db.js';
import { registerAndLogin } from '../../../tests/helpers/auth.js';

vi.mock('../../config.js', async (original) => {
  const actual = await original<typeof import('../../config.js')>();
  return { ...actual, config: { ...actual.config, HWID_MAX_DEVICES_PER_USER: 6 } };
});

let app: FastifyInstance;
let auth: { authorization: string };
beforeAll(async () => { app = await buildApp(); });
beforeEach(async () => {
  await cleanDatabase();
  auth = { authorization: 'Bearer ' + await registerAndLogin(app) };
});
afterAll(async () => { await app.close(); await prisma.$disconnect(); await closeRedis(); });

const read = (url: string) => app.inject({ url, headers: auth });
async function create(path: string, payload: Record<string, unknown>) {
  const res = await app.inject({ method: 'POST', url: '/api/' + path, headers: auth, payload });
  expect(res.statusCode, path).toBe(201);
  return res.json();
}
async function devices(search: string) {
  const result = await read('/api/hwid-devices?' + search);
  expect(result.statusCode).toBe(200);
  expect(result.headers['cache-control']).toBe('no-store');
  return result.json();
}
const buckets = (...users: number[]) => users.map((n, index) => ({ bucket: index < 4 ? String(index + 1) : '5+', users: n }));
const fetchAs = (token: string, hwid: string, client = 'Happ/1') =>
  app.inject({ url: config.SUBSCRIPTION_PATH_PREFIX + '/' + token + '?format=raw', headers: { 'x-hwid': hwid, 'user-agent': client } });

describe('device inventory and subscription request history', () => {
  it('uses the full per-user count before filters, releases one slot and enforces it on the next subscription fetch', async () => {
    const squad = await create('squads', { name: 'devices', hwidDeviceLimit: 2 });
    const user = await create('users', { username: 'device_fixture', groupIds: [squad.id] });
    expect((await fetchAs(user.subscriptionToken, 'test-phone')).statusCode).toBe(200);
    expect((await fetchAs(user.subscriptionToken, 'test-tablet')).statusCode).toBe(200);
    const denied = await fetchAs(user.subscriptionToken, 'test-third');
    expect(denied.statusCode).toBe(403);
    expect(denied.json().error).toBe('HWID_LIMIT');
    const matched = await devices('search=test-phone&atLimit=true&limit=1');
    expect(matched).toMatchObject({ total: 1, users: 1, atLimit: 1, distribution: buckets(0, 1, 0, 0, 0) });
    expect(matched.rows[0]).toMatchObject({ userId: user.id, hwid: 'test-phone', used: 2, cap: 2, client: 'Happ' });
    const kept = await devices('search=test-tablet');
    const deleted = await app.inject({ method: 'DELETE', url: '/api/hwid-devices/' + matched.rows[0].id, headers: auth });
    expect(deleted.statusCode).toBe(204);
    const now = await devices('search=device_fixture');
    expect(now.rows.map((d: {id:string}) => d.id)).toEqual([kept.rows[0].id]);
    expect(now.distribution).toEqual(buckets(1, 0, 0, 0, 0));
    expect((await devices('atLimit=true')).total).toBe(0);
    expect((await fetchAs(user.subscriptionToken, 'test-third')).statusCode).toBe(200);
    expect((await fetchAs(user.subscriptionToken, 'test-phone')).statusCode).toBe(403);
    await prisma.user.update({ where: { id: user.id }, data: { hwidDeviceLimit: 0 } });
    for (let i = 0; i < 4; i++) expect((await fetchAs(user.subscriptionToken, 'more-' + i)).statusCode).toBe(200);
    await prisma.hwidUserDevice.updateMany({ where: { userId: user.id }, data: { clientFamily: null } });
    const page = await devices('search=device_fixture&offset=4&limit=1');
    expect(page).toMatchObject({ total: 6, atLimit: 0, distribution: buckets(0, 0, 0, 0, 1), rows: [{ cap: null, client: null, used: 6 }] });
    expect((await devices('search=missing')).distribution).toEqual(buckets(0, 0, 0, 0, 0));
    await prisma.user.update({ where: { id: user.id }, data: { hwidDeviceLimit: 12 } });
    expect((await fetchAs(user.subscriptionToken, 'seventh')).statusCode).toBe(403);
    expect((await devices('atLimit=true&limit=1'))).toMatchObject({ atLimit: 1, rows: [{ used: 6, cap: 6 }] });
  });
  it('filters request families and the current host audience, preserves older nulls and searches the full matching page', async () => {
    const profile = await create('profiles', { name: 'insights-profile', protocol: 'xray', config: { security: 'none', network: 'ws' } });
    const node = await create('nodes', { name: 'insights-node', address: 'insights.test', protocol: 'xray' });
    const first = await create('hosts', { profileId: profile.id, nodeId: node.id, port: 12345, remark: 'First' });
    const second = await create('hosts', { profileId: profile.id, nodeId: node.id, port: 12345, remark: 'Second' });
    const group = await create('squads', { name: 'first-host', profileIds: [profile.id], hostIds: [first.id] });
    const other = await create('squads', { name: 'second-host', profileIds: [profile.id], hostIds: [second.id] });
    const a = await create('users', { username: 'reader_a', groupIds: [group.id] });
    const b = await create('users', { username: 'reader_b', groupIds: [other.id] });
    expect((await fetchAs(a.subscriptionToken, 'one', 'Happ/1')).statusCode).toBe(200);
    await vi.waitFor(async () =>
      expect(await prisma.subscriptionRequestHistory.count({ where: { userId: a.id } })).toBeGreaterThan(0));
    await prisma.subscriptionRequestHistory.createMany({ data: [
      { userId: a.id, userAgent: 'SFI/1.0', format: 'singbox', requestIp: '192.0.2.41' },
      { userId: a.id, userAgent: null }, { userId: a.id, userAgent: '\t ' },
      { userId: b.id, userAgent: 'Happ/1', format: 'raw' },
      { userId: a.id, userAgent: 'Happ/old', requestedAt: new Date(Date.now() - 8 * 86400000) },
    ] });
    const list = async (suffix: string) => {
      const res = await read('/api/dashboard/subscription-requests?' + suffix);
      expect(res.statusCode).toBe(200);
      expect(res.headers['cache-control']).toBe('no-store');
      return res.json();
    };
    const rows = await list('hostId=' + first.id + '&client=Happ');
    expect(rows).toMatchObject({ total: 1, users: 1, rows: [{ username: 'reader_a', client: 'Happ', format: 'raw' }] });
    expect(new Date(rows.hostChangedAt).getTime()).toBeGreaterThan(0);
    expect(rows.byHourUtc.reduce((n: number, count: number) => n + count, 0)).toBe(1);
    expect((await list('hostId=' + second.id + '&client=Happ')).rows[0].username).toBe('reader_b');
    expect((await list('client=sing-box&search=192.0.2.41')).rows[0].username).toBe('reader_a');
    expect((await list('client=Unknown&offset=1&limit=1'))).toMatchObject({ total: 2, rows: [{ client: 'Unknown', format: null, address: null }] });
    expect((await read('/api/dashboard/subscription-requests?hostId=' + randomUUID())).statusCode).toBe(404);
  });
  it('requires an operator session even for a full token and restricts a monitoring token to its documented aggregate operations', async () => {
    const node = await create('nodes', { name: 'synthetic-private-node', address: 'private-node.test', protocol: 'xray' });
    const monitor = await create('api-tokens', { name: 'monitor-fixture', scopes: ['monitor:read'] });
    const full = await create('api-tokens', { name: 'full-fixture', scopes: ['*'] });
    const tokenHeaders = { authorization: 'Bearer ' + monitor.token };
    const privatePaths = ['/api/hwid-devices', '/api/dashboard/subscription-requests'];
    for (const url of privatePaths) {
      expect((await app.inject({ url })).statusCode).toBe(401);
      expect((await app.inject({ url, headers: { authorization: 'Bearer ' + full.token } })).statusCode).toBe(403);
    }
    for (const url of ['/api/dashboard/overview', '/api/dashboard/traffic-series?period=1h', '/api/dashboard/http-stats', '/api/system/version']) {
      const res = await app.inject({ url, headers: tokenHeaders });
      expect(res.statusCode, url).toBe(200);
      if (url.endsWith('/overview')) {
        expect(res.json()).not.toHaveProperty('nodes');
        expect(res.json()).not.toHaveProperty('topUsersToday');
        expect(res.json()).not.toHaveProperty('recentEvents');
        expect(res.body).not.toContain(node.address);
        expect((await read(url)).json().nodes[0].address).toBe(node.address);
      }
    }
    for (const url of [...privatePaths, '/metrics', '/admin/queues', '/api/dashboard/insights', '/api/users', '/api/settings', '/api/api-tokens']) {
      expect((await app.inject({ url, headers: tokenHeaders })).statusCode, url).toBe(403);
    }
    expect((await app.inject({ method: 'PUT', url: '/api/settings', headers: tokenHeaders, payload: {} })).statusCode).toBe(403);
    expect((await app.inject({ method: 'DELETE', url: '/api/hwid-devices/' + randomUUID(), headers: tokenHeaders })).statusCode).toBe(403);
    expect((await app.inject({ method: 'POST', url: '/api/users', headers: tokenHeaders, payload: { username: 'not_created' } })).statusCode).toBe(403);
  });
});
