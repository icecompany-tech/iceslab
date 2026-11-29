import { createHash } from 'node:crypto';
import { createRequire } from 'node:module';
import { Queue, type Job, type JobType } from 'bullmq';
import { Redis } from 'ioredis';

export const queueNames = ['inbound-sync', 'node-users', 'geo-sets', 'cron-tasks'] as const;
export type QueueName = typeof queueNames[number];
export const jobStates = ['failed', 'waiting', 'active', 'delayed', 'completed'] as const;
export type QueueState = typeof jobStates[number];
const pageSize = 50;

// Use the very same Lua operations as Job.remove and Job.retry inside WATCH/MULTI.
// A failed job moving into a worker between confirmation and EXEC cancels the write.
const commands: Pick<typeof import('bullmq/dist/esm/scripts/index.js'), 'removeJob' | 'reprocessJob'> =
  createRequire(import.meta.url)('bullmq/dist/cjs/scripts/index.js');

export class QueueChanged extends Error {}
export class QueueUnavailable extends Error {}

export async function withQueues<T>(url: string, work: (queue: (name: QueueName) => Queue, client: Redis) => Promise<T>, prefix?: string) {
  // Worker connections buffer through outages. An operator action must never replay on reconnect.
  const client = new Redis(url, { lazyConnect: true, connectTimeout: 2000, commandTimeout: 3000,
    retryStrategy: () => null, maxRetriesPerRequest: 0, enableOfflineQueue: false, autoResendUnfulfilledCommands: false });
  const opened = new Map<QueueName, Queue>();
  try {
    await client.connect();
    return await work((name) => {
      let queue = opened.get(name);
      if (!queue) {
        queue = new Queue(name, { connection: client, skipMetasUpdate: true, ...(prefix && { prefix }) });
        opened.set(name, queue);
      }
      return queue;
    }, client);
  } catch (error) {
    if (error instanceof QueueChanged) throw error;
    throw new QueueUnavailable();
  } finally {
    await Promise.allSettled([...opened.values()].map((queue) => queue.close()));
    client.disconnect();
  }
}

export async function queueSummary(queue: Queue) {
  const [counts, paused, metrics] = await Promise.all([
    queue.getJobCounts(...jobStates, 'prioritized', 'waiting-children'), queue.isPaused(), queue.getMetrics('completed', 0, 1439),
  ]);
  // The first bucket is the minute before prevTS. Idle workers do not emit zeros until
  // their next completion, so align the retained buckets to the current wall clock.
  const age = Math.max(0, Math.floor(Date.now() / 60000) - Math.floor(metrics.meta.prevTS / 60000));
  // No historic total is known before the first full day's telemetry.
  const completed24h = !metrics.meta.prevTS || metrics.count + age < 1440 ? null : age >= 1440 ? 0 :
    metrics.meta.count - metrics.meta.prevCount + metrics.data.slice(0, 1439 - age).reduce((a, b) => a + b, 0);
  return { name: queue.name, paused, completed24h, waiting: counts.waiting + counts.paused + counts.prioritized + counts['waiting-children'],
    active: counts.active, delayed: counts.delayed, failed: counts.failed, completed: counts.completed };
}

const safeJobs = new Set(['applyNodeInbounds', 'addUser', 'removeUser', 'backfillNode', 'fetchBuiltin', 'fetchUrl']);
function failureKind(reason: string | undefined) {
  if (!reason) return null;
  if (/timeout|timed out|ETIMEDOUT/i.test(reason)) return 'timeout';
  if (/ECONNREFUSED/.test(reason)) return 'refused';
  if (/certificate|TLS handshake/i.test(reason)) return 'tls';
  if (/^\d+\/\d+ nodes failed for /.test(reason)) return 'nodes';
  return 'failed';
}

function reference(queue: string, job: Job) {
  return createHash('sha256').update(JSON.stringify([queue, job.id, job.timestamp, job.finishedOn ?? 0, job.attemptsMade])).digest('hex');
}
function project(queue: Queue, job: Job, cronNames: ReadonlySet<string>) {
  const id = job.id!;
  const ref = reference(queue.name, job);
  return { ref, id: /^\d{1,18}$/.test(id) ? id : ref.slice(0, 12),
    operation: (queue.name === 'cron-tasks' ? cronNames : safeJobs).has(job.name) ? job.name : 'job',
    attempts: job.attemptsMade, maxAttempts: Math.max(1, job.opts.attempts ?? 1),
    createdAt: job.timestamp, startedAt: job.processedOn ?? null, finishedAt: job.finishedOn ?? null,
    target: ['addUser', 'removeUser'].includes(job.name) && typeof job.data?.userId === 'string' ? 'user' :
      ['applyNodeInbounds', 'backfillNode'].includes(job.name) && typeof job.data?.nodeId === 'string' ? 'node' :
      job.name === 'fetchUrl' && typeof job.data?.setId === 'string' ? 'geo-set' : null,
    reason: failureKind(job.failedReason) };
}

async function waitingPage(queue: Queue, offset: number) {
  const counts = await queue.getJobCounts('waiting', 'prioritized', 'waiting-children');
  // BullMQ paginates each requested state separately. Consume one shared offset
  // across the ordinary/paused FIFO, priority and dependency queues.
  const groups: [JobType, number][] = [
    ['waiting', counts.waiting + counts.paused], ['prioritized', counts.prioritized], ['waiting-children', counts['waiting-children']],
  ];
  const jobs: Job[] = [];
  for (const [type, count] of groups) {
    if (offset < count && jobs.length < pageSize) {
      jobs.push(...await queue.getJobs(type, offset, offset + pageSize - jobs.length - 1));
    }
    offset = Math.max(0, offset - count);
  }
  return jobs;
}

export async function listJobs(queue: Queue, state: QueueState, offset: number, cronNames: ReadonlySet<string>) {
  const jobs = state === 'waiting' ? await waitingPage(queue, offset) :
    await queue.getJobs(state, offset, offset + pageSize - 1);
  const rows = jobs.map((job) => project(queue, job, cronNames));
  return { rows, pageSize, queue: await queueSummary(queue) };
}

export async function changeFailed(queue: Queue, client: Redis, action: 'retry' | 'clear', refs: string[], offset: number) {
  await client.watch(queue.keys.failed);
  const jobs = await queue.getJobs('failed', offset, offset + pageSize - 1);
  const wanted = new Set(refs);
  const selected = jobs.filter((job) => wanted.has(reference(queue.name, job)));
  if (selected.length !== refs.length) throw new QueueChanged();
  const transaction = client.multi();
  for (const job of selected) {
    const id = job.id!;
    const keys = queue.keys;
    if (action === 'clear') {
      transaction.eval(commands.removeJob.content, commands.removeJob.keys, queue.toKey(id), keys.repeat, id, '0', queue.toKey(''));
    } else {
      transaction.eval(commands.reprocessJob.content, commands.reprocessJob.keys,
        queue.toKey(id), keys.events, keys.failed, keys.wait, keys.meta, keys.paused, keys.active, keys.marker,
        id, job.opts.lifo ? 'RPUSH' : 'LPUSH', 'failedReason', 'failed', '0', '0');
    }
  }
  const results = await transaction.exec();
  if (!results) throw new QueueChanged();
  return { affected: results.filter(([error, result]) => !error && result === 1).length, requested: refs.length };
}
