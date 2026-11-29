import { describe, expect, it } from 'vitest';
import { httpWindows } from './http-stats.js';

const start = Date.UTC(2026, 0, 1, 12, 0);
const minute = 60_000;

describe('HTTP metric windows', () => {
  it('reports actual status families and marks time before collection as unknown', () => {
    const stats = httpWindows(start);
    stats.observe('GET /api/users/:id', 200, 7, start);
    stats.observe('GET /api/users/:id', 403, 13, start + 1);
    stats.observe('GET /api/users/:id', 503, 21, start + minute);
    const report = stats.read('1h', start + minute);
    expect(report.total).toBe(3);
    expect(report.rows).toEqual([{ route: 'GET /api/users/:id', total: 3, ok: 1, clientErrors: 1, serverErrors: 1, p50Ms: 21, p95Ms: 21 }]);
    expect(report.series.filter(b => b.observed)).toHaveLength(2);
    expect(report.series.at(-1)?.serverErrors).toBe(1);
  });
  it('expires old buckets independently and returns no latency estimate without traffic', () => {
    const stats = httpWindows(start);
    stats.observe('GET /api/nodes', 204, 41, start);
    const later = start + 60 * minute;
    stats.observe('GET /api/users', 200, 5, later);
    expect(stats.read('1h', later).rows.map(r => r.route)).toEqual(['GET /api/users']);
    expect(stats.read('24h', later).total).toBe(2);
    const afterWeek = stats.read('7d', later + 7 * 24 * 60 * minute);
    expect(afterWeek.total).toBe(0);
    expect(afterWeek.p95Ms).toBeNull();
  });
});
