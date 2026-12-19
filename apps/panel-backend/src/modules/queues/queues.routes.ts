import type { FastifyInstance } from 'fastify';
import { z } from 'zod';
import { config } from '../../config.js';
import { requireAuth } from '../auth/auth.hook.js';
import { CRON_JOBS } from '../scheduler/cron-jobs.js';
import { changeFailed, jobStates, listJobs, queueNames, queueSummary, QueueChanged, QueueUnavailable, withQueues } from './queues.service.js';

const params = z.object({ name: z.enum(queueNames) });
const paging = z.coerce.number().int().min(0).max(Number.MAX_SAFE_INTEGER - 50).default(0);
const selection = z.object({ refs: z.array(z.string().regex(/^[a-f0-9]{64}$/)).min(1).max(50), offset: paging }).strict();
const cronNames = new Set(CRON_JOBS.map((job) => job.name));

export async function queuesRoutes(app: FastifyInstance, options: { queuePrefix?: string }) {
  app.addHook('onRequest', requireAuth);
  app.addHook('onSend', async (_req, reply) => { reply.header('cache-control', 'no-store'); });
  app.setErrorHandler((error, _req, reply) => {
    if (error instanceof QueueChanged) return reply.code(409).send({ error: 'QUEUE_CHANGED' });
    if (error instanceof QueueUnavailable) return reply.code(503).send({ error: 'QUEUE_UNAVAILABLE' });
    if (error instanceof z.ZodError) return reply.code(400).send({ error: 'INVALID' });
    throw error;
  });
  app.get('/api/queues', async () => withQueues(config.REDIS_URL, async (get) =>
    ({ queues: await Promise.all(queueNames.map((name) => queueSummary(get(name)))) }), options.queuePrefix));
  app.get('/api/queues/:name/jobs', async (req, reply) => {
    const target = params.safeParse(req.params);
    if (!target.success) return reply.code(404).send({ error: 'QUEUE_NOT_FOUND' });
    const { state, offset } = z.object({ state: z.enum(jobStates).default('failed'), offset: paging }).parse(req.query);
    return withQueues(config.REDIS_URL, async (get) => listJobs(get(target.data.name), state, offset, cronNames), options.queuePrefix);
  });
  app.post('/api/queues/:name/:action', async (req, reply) => {
    const target = params.extend({ action: z.enum(['pause', 'resume', 'retry', 'clear']) }).safeParse(req.params);
    if (!target.success) return reply.code(404).send({ error: 'QUEUE_NOT_FOUND' });
    const { name, action } = target.data;
    if (action === 'pause' || action === 'resume') {
      await withQueues(config.REDIS_URL, async (get) => get(name)[action](), options.queuePrefix);
      return { paused: action === 'pause' };
    }
    const { refs, offset } = selection.parse(req.body);
    return withQueues(config.REDIS_URL, async (get, client) => changeFailed(get(name), client, action, refs, offset), options.queuePrefix);
  });
}
