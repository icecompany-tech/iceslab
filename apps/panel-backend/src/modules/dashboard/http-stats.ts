import type { FastifyInstance } from 'fastify';
import { requireAuth } from '../auth/auth.hook.js';

const minute = 60_000;
const hour = 60 * minute;
const boundsMs = [1, 2, 5, 10, 25, 50, 100, 250, 500, 1_000, 2_500, 5_000, 10_000, 30_000];
const periods = { '1h': [minute, 60], '24h': [hour, 24], '7d': [hour, 168] } as const;
type Period = keyof typeof periods;

function counter() {
  return { total: 0, ok: 0, clientErrors: 0, serverErrors: 0, bins: new Uint32Array(boundsMs.length + 1), maxMs: 0 };
}
type Counter = ReturnType<typeof counter>;
type Bucket = { tick: number; routes: Map<string, Counter> };

function merge(to: Counter, from: Counter) {
  to.total += from.total;
  to.ok += from.ok;
  to.clientErrors += from.clientErrors;
  to.serverErrors += from.serverErrors;
  to.maxMs = Math.max(to.maxMs, from.maxMs);
  for (let i = 0; i < to.bins.length; i++) to.bins[i]! += from.bins[i]!;
}

function percentile(c: Counter, fraction: number) {
  if (c.total === 0) return null;
  const threshold = Math.ceil(c.total * fraction);
  let sum = 0;
  for (const [i, count] of c.bins.entries()) {
    sum += count;
    if (sum >= threshold) return Math.min(boundsMs[i] ?? c.maxMs, c.maxMs);
  }
  return c.maxMs;
}

function describe(c: Counter) {
  return { total: c.total, ok: c.ok, clientErrors: c.clientErrors, serverErrors: c.serverErrors,
    p50Ms: percentile(c, 0.5), p95Ms: percentile(c, 0.95) };
}

// Store counts and latency histograms per declared route. The clock selects a slot
// in each fixed-length ring, so idle periods and process restarts need no cleanup job.
export function httpWindows(startedAt = Date.now()) {
  const minuteRing: Bucket[] = [];
  const hourRing: Bucket[] = [];
  return {
    observe(route: string, status: number, elapsedMs: number, now: number) {
      const ms = Math.max(0, Math.ceil(elapsedMs));
      const first = boundsMs.findIndex(limit => ms <= limit);
      const bin = first < 0 ? boundsMs.length : first;
      for (const [ring, width, length] of [[minuteRing, minute, 60], [hourRing, hour, 168]] as const) {
        const tick = Math.floor(now / width);
        const slot = tick % length;
        if (ring[slot]?.tick !== tick) ring[slot] = { tick, routes: new Map() };
        const routes = ring[slot]!.routes;
        const c = routes.get(route) ?? counter();
        if (!c.total) routes.set(route, c);
        c.total++;
        if (status >= 200 && status < 300) c.ok++;
        if (status >= 400 && status < 500) c.clientErrors++;
        if (status >= 500) c.serverErrors++;
        c.bins[bin]!++;
        c.maxMs = Math.max(c.maxMs, ms);
      }
    },
    read(period: Period, now: number) {
      const [width, length] = periods[period];
      const ring = width === minute ? minuteRing : hourRing;
      const first = Math.floor(now / width) - length + 1;
      const routes = new Map<string, Counter>();
      const series = Array.from({ length }, (_, index) => {
        const tick = first + index;
        const bucket = ring[tick % (width === minute ? 60 : 168)];
        let total = 0, serverErrors = 0;
        if (bucket?.tick === tick) {
          for (const [route, c] of bucket.routes) {
            const sum = routes.get(route) ?? counter();
            if (!sum.total) routes.set(route, sum);
            merge(sum, c);
            total += c.total;
            serverErrors += c.serverErrors;
          }
        }
        return { at: new Date(tick * width).toISOString(), observed: (tick + 1) * width > startedAt, total, serverErrors };
      });
      const overall = counter();
      const rows = [...routes].map(([route, c]) => {
        merge(overall, c);
        return { route, ...describe(c) };
      }).sort((a, b) => b.total - a.total || a.route.localeCompare(b.route));
      const seconds = Math.max(1, (now - Math.max(startedAt, first * width)) / 1_000);
      return { startedAt: new Date(startedAt).toISOString(), series, rows, ...describe(overall), perSecond: overall.total / seconds };
    },
  };
}

export function registerHttpStats(app: FastifyInstance) {
  const windows = httpWindows();
  const path = '/api/dashboard/http-stats';
  app.addHook('onResponse', async (request, reply) => {
    const route = request.routeOptions.url;
    if (route?.startsWith('/api/') && route !== path) {
      windows.observe(request.method + ' ' + route, reply.statusCode, reply.elapsedTime, Date.now());
    }
  });
  app.get<{ Querystring: { period?: Period } }>(path, {
    onRequest: [requireAuth],
    schema: { querystring: { type: 'object', properties: { period: { type: 'string', enum: Object.keys(periods) } } } },
  }, async (request, reply) => reply.header('Cache-Control', 'no-store').send(windows.read(request.query.period ?? '24h', Date.now())));
}
