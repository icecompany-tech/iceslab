import { randomUUID } from 'node:crypto';
import Fastify, { type FastifyReply, type FastifyRequest } from 'fastify';
import { Queue, Worker } from 'bullmq';
import { Redis } from 'ioredis';
import { afterAll, beforeAll, describe, expect, it, vi } from 'vitest';
import { enforceScopes } from '../auth/scope.hook.js';
import { config } from '../../config.js';
import { queuesRoutes } from './queues.routes.js';
import { queueSummary } from './queues.service.js';

// The route tests use the project's test Redis; all BullMQ keys have a unique prefix.
// Identity is supplied at the auth boundary. The real global scope hook still runs.
vi.mock('../auth/auth.hook.js', () => ({
  requireAuth: async (req: FastifyRequest, reply: FastifyReply) => {
    const scope = req.headers['x-test-scope'];
    if (typeof scope !== 'string') return reply.code(401).send({});
    req.apiToken = { id: 'test', name: 'synthetic', scopes: [scope] };
  },
}));

describe('operator queues over Fastify and BullMQ', () => {
  const prefix = 'queue-test-' + randomUUID();
  const app = Fastify();
  const marker = 'SYNTHETIC_PRIVATE_DETAIL';
  let client: Redis;
  let queue: Queue;
  const base = '/api/queues/node-users';
  const read = (url: string) => app.inject({ url, headers: { 'x-test-scope': 'queues:read' } });
  const post = (path: string, body?: object, scope = 'queues:write') => app.inject({
    method: 'POST', url: base + '/' + path, headers: { 'x-test-scope': scope }, payload: body,
  });
  beforeAll(async () => {
    client = new Redis(config.REDIS_URL, { maxRetriesPerRequest: null });
    queue = new Queue('node-users', { connection: client, prefix });
    app.addHook('preHandler', enforceScopes);
    await app.register(queuesRoutes, { queuePrefix: prefix });
  });
  afterAll(async () => {
    await app.close();
    await queue.obliterate({ force: true });
    await queue.close();
    await client.quit();
  });
  it('guards both verbs and allows only registered queues, states and selections', async () => {
    expect((await app.inject({ url: '/api/queues' })).statusCode).toBe(401);
    expect((await post('pause', undefined, 'queues:read')).statusCode).toBe(403);
    expect((await app.inject({ url: '/api/queues', headers: { 'x-test-scope': 'users:read' } })).statusCode).toBe(403);
    const response = await read('/api/queues');
    expect(response.headers['cache-control']).toBe('no-store');
    expect(response.json().queues).toHaveLength(4);
    expect((await read('/api/queues/unknown/jobs')).statusCode).toBe(404);
    expect((await read(base + '/jobs?state=anything')).statusCode).toBe(400);
    expect((await post('clear', { refs: [] })).statusCode).toBe(400);
  });
  it('pauses/resumes actual workers, retries and clears the confirmed failures only', async () => {
    const worker = new Worker('node-users', async (job) => {
      if (job.data.fail && !job.attemptsMade) throw new Error(marker + ' ETIMEDOUT');
      return marker;
    }, { connection: client, prefix, metrics: { maxDataPoints: 1440 } });
    try {
      await queue.add(marker, { fail: true, marker }, { jobId: marker });
      await queue.add('addUser', { fail: true, marker });
      await vi.waitFor(async () => expect(await queue.getFailedCount()).toBe(2), { timeout: 5000 });
      const failed = await read(base + '/jobs');
      expect(failed.statusCode).toBe(200);
      expect(failed.body).not.toContain(marker);
      expect(failed.json().rows[0].reason).toBe('timeout');
      const [first, second] = failed.json().rows;
      expect((await post('pause')).statusCode).toBe(200);
      await queue.add('backfillNode', {});
      await queue.add('backfillNode', {}, { priority: 2 });
      await queue.add('backfillNode', {}, { delay: 60000 });
      const both = await Promise.all([post('retry', { refs: [first.ref] }), post('clear', { refs: [first.ref] })]);
      expect(both.map((r) => r.statusCode).sort()).toEqual([200, 409]);
      expect((await post('retry', { refs: [first.ref] })).statusCode).toBe(409);
      expect((await post('clear', { refs: [first.ref, second.ref] })).statusCode).toBe(409);
      expect(await queue.getFailedCount()).toBe(1);
      expect((await post('clear', { refs: [second.ref] })).json()).toEqual({ affected: 1, requested: 1 });
      expect((await read(base + '/jobs')).json().rows).toEqual([]);
      const waiting = (await read(base + '/jobs?state=waiting')).json();
      expect(waiting.queue.paused).toBe(true);
      expect(waiting.rows.length).toBe(waiting.queue.waiting);
      expect(waiting.rows.length).toBeGreaterThanOrEqual(1);
      expect((await read(base + '/jobs?state=delayed')).json().rows).toHaveLength(1);
      expect((await post('resume')).statusCode).toBe(200);
      await vi.waitFor(async () => expect(await queue.getCompletedCount()).toBe(waiting.rows.length), { timeout: 5000 });
      expect((await read(base + '/jobs?state=completed')).body).not.toContain(marker);
      expect((await queueSummary(queue)).completed24h).toBeNull();
    } finally {
      await worker.close();
    }
  });
  it('allows an active job to finish on pause and holds the next job until resume', async () => {
    let release!: () => void;
    const gate = new Promise<void>(resolve => { release = resolve; });
    const worker = new Worker('node-users', async (job) => {
      if (job.name === 'backfillNode') await gate;
    }, { connection: client, prefix });
    try {
      await queue.add('backfillNode', { nodeId: marker }, { jobId: 'active-marker' });
      await vi.waitFor(async () => expect(await queue.getActiveCount()).toBe(1));
      expect((await post('pause')).statusCode).toBe(200);
      const current = await read(base + '/jobs?state=active');
      expect(current.json().rows).toMatchObject([{ operation: 'backfillNode', target: 'node', finishedAt: null }]);
      expect(current.body).not.toContain(marker);
      await queue.add('addUser', { userId: marker }, { jobId: 'waiting-marker' });
      release();
      await vi.waitFor(async () => expect(await queue.getJobState('active-marker')).toBe('completed'));
      expect(await queue.getWaitingCount()).toBe(1);
      expect((await post('resume')).statusCode).toBe(200);
      await vi.waitFor(async () => expect(await queue.getJobState('waiting-marker')).toBe('completed'));
    } finally { release(); await worker.close(); }
  });
  it('returns unknown until a full day is retained and accounts for idle minutes', async () => {
    const key = queue.toKey('metrics:completed');
    const minute = Math.floor(Date.now() / 60000);
    await client.hset(key, { count: 4, prevCount: 3, prevTS: (minute - 1438) * 60000 });
    await client.lpush(key + ':data', ...Array.from({ length: 1440 }, () => 2));
    expect((await queueSummary(queue)).completed24h).toBe(3);
    await client.hset(key, 'prevTS', (minute - 1440) * 60000);
    expect((await queueSummary(queue)).completed24h).toBe(0);
  });
});
