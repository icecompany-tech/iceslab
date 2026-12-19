import { createHash, randomBytes, randomUUID } from 'node:crypto';
import Fastify from 'fastify';
import { afterAll, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';
import { ZodError } from 'zod';
import { cleanDatabase } from '../../../tests/helpers/db.js';
import { config } from '../../config.js';
import { prisma } from '../../prisma.js';
import { enforceScopes } from '../auth/scope.hook.js';
import { subscriptionRoutes } from '../subscription/subscription.routes.js';
import { srrRoutes } from './srr.routes.js';
import { invalidateSrrCache } from './srr.service.js';

vi.mock('../../lib/infra/redis.js', () => ({
  redis: {
    keys: vi.fn().mockResolvedValue([]), del: vi.fn().mockResolvedValue(0),
    get: vi.fn().mockResolvedValue(null), set: vi.fn().mockResolvedValue('OK'),
    incr: vi.fn().mockResolvedValue(1),
  },
}));

const app = Fastify();
const first = { authorization: `Bearer icp_${randomUUID()}` };
const second = { authorization: `Bearer icp_${randomUUID()}` };
const reader = { authorization: `Bearer icp_${randomUUID()}` };

beforeAll(async () => {
  app.setErrorHandler((error, _request, reply) => {
    if (error instanceof ZodError) return reply.code(400).send({ error: 'VALIDATION_ERROR' });
    return reply.send(error);
  });
  app.addHook('preHandler', enforceScopes);
  await app.register(srrRoutes);
  await app.register(subscriptionRoutes);
});

beforeEach(async () => {
  await cleanDatabase();
  invalidateSrrCache();
  await prisma.apiToken.createMany({
    data: [first, second, reader].map(({ authorization }, index) => ({
      name: `Order test ${index}`,
      tokenHash: createHash('sha256').update(authorization.slice(7)).digest('hex'),
      scopes: index === 2 ? ['srr:read'] : ['srr:read', 'srr:write'],
      lastUsedAt: new Date(),
    })),
  });
});

afterAll(async () => {
  await cleanDatabase();
  await app.close();
  await prisma.$disconnect();
});

async function add(name: string, priority: number, format = 'raw', uaPattern = 'TestClient') {
  const res = await app.inject({
    method: 'POST', url: '/api/srr', headers: first, payload: { name, priority, format, uaPattern },
  });
  expect(res.statusCode, res.body).toBe(201);
  return res.json<{ id: string }>().id;
}

async function list(headers = second) {
  const res = await app.inject({ url: '/api/srr', headers });
  expect(res.statusCode).toBe(200);
  return res.json<{ rules: { id: string; priority: number }[] }>().rules;
}

function move(expectedIds: string[], ids: string[], headers = first) {
  return app.inject({ method: 'PUT', url: '/api/srr/reorder', headers, payload: { expectedIds, ids } });
}

describe('delivery rule order', () => {
  it('commits exactly one competing order, keeps catch-all last and accepts a retry', async () => {
    const a = await add('A', 10);
    const b = await add('B', 20);
    const c = await add('C', 30);
    const fallback = await add('Fallback', 50, 'plain', '^.*$');
    const before = (await list(first)).map(row => row.id);
    expect((await list()).map(row => row.id)).toEqual(before);
    expect((await move(before, [fallback, a, b, c])).json()).toMatchObject({ error: 'SRR_FALLBACK_LAST' });
    const proposals = [[b, a, c, fallback], [c, a, b, fallback]];
    const results = await Promise.all([move(before, proposals[0]!), move(before, proposals[1]!, second)]);
    expect(results.map(res => res.statusCode).sort()).toEqual([200, 409]);
    const winner = results.find(res => res.statusCode === 200)!.json<{ ids: string[] }>().ids;
    expect(results.find(res => res.statusCode === 409)!.json()).toEqual({ error: 'SRR_ORDER_CONFLICT', ids: winner });
    expect((await list()).map(row => row.id)).toEqual(winner);
    expect((await move(before, winner)).json()).toEqual({ ids: winner });
  });

  it('rejects stale, partial and unauthorized writes without changing a row', async () => {
    const a = await add('First', 1);
    const b = await add('Second', 2);
    const old = [a, b];
    const c = await add('New', 3);
    const full = [a, b, c];
    expect((await move(old, [b, a])).statusCode).toBe(409);
    expect((await move(full, [a, c, c])).statusCode).toBe(400);
    expect((await move(full, [c, a])).statusCode).toBe(400);
    expect((await move(full, [c, b, a], reader)).statusCode).toBe(403);
    expect((await list(reader)).map(row => row.id)).toEqual(full);
    expect((await app.inject({ method: 'DELETE', url: `/api/srr/${b}`, headers: first })).statusCode).toBe(204);
    expect((await move(full, [c, b, a])).json()).toEqual({ error: 'SRR_ORDER_CONFLICT', ids: [a, c] });
  });

  it('changes the served file on the next request, including old rules tied at the last priority', async () => {
    const a = await add('Line links', 10000, 'raw');
    const b = await add('JSON document', 10000, 'singbox');
    const userId = randomUUID();
    const token = randomBytes(24).toString('hex');
    await prisma.user.create({ data: {
      id: userId, xrayUuid: userId, username: 'order-test', shortId: 'order-test', subscriptionToken: token,
      hysteriaPassword: 'test', naivePassword: 'test', amneziawgPrivateKey: 'test', amneziawgPublicKey: 'test',
    } });
    const download = () => app.inject({ url: `${config.SUBSCRIPTION_PATH_PREFIX}/${token}`, headers: { 'user-agent': 'TestClient' } });
    const previous = (await list()).map(row => row.id);
    expect(previous).toEqual([a, b]);
    expect((await download()).body).toBe('');
    expect((await download()).statusCode).toBe(200);
    expect((await move(previous, [b, a])).statusCode).toBe(200);
    expect((await list()).map(({ priority }) => priority)).toEqual([9999, 10000]);
    const file = await download();
    expect(file.statusCode, file.body).toBe(200);
    expect(file.json()).toHaveProperty('outbounds');
    expect((await app.inject({ method: 'PUT', url: `/api/srr/${a}`, headers: second, payload: { priority: 0 } })).statusCode).toBe(200);
    expect((await download()).body).toBe('');
  });
});
