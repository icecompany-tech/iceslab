import { describe, it, expect, beforeEach, afterEach, afterAll, vi } from 'vitest';
import type { FastifyInstance } from 'fastify';
import { ADMIN_AUDIT_LOGIN_REFUSAL_CAP } from '@iceslab/shared';
import { buildApp } from '../../app.js';
import { prisma } from '../../prisma.js';
import { closeRedis, redis } from '../../lib/infra/redis.js';
import { config } from '../../config.js';
import { cleanDatabase } from '../../../tests/helpers/db.js';
import { registerAdmin } from '../../../tests/helpers/auth.js';
import { resetLoginCapCountersForTest, setLoginCapCounterForTest, setLoginCapLimitsForTest } from './login-cap.js';

// Pin only the audit window. Fastify, Redis expiry and account locks keep real time.
const auditClock = vi.hoisted(() => ({ now: 0 }));
vi.mock('./login-cap.js', async (load) => {
  const actual = await load<typeof import('./login-cap.js')>();
  return {
    ...actual,
    admitRefusedSignIn: (network: string) => actual.admitRefusedSignIn(network, auditClock.now),
  };
});

vi.mock('../../lib/notify/telegram-notify.js', async (real) => ({
  ...(await real<typeof import('../../lib/notify/telegram-notify.js')>()),
  notifyTelegramAsync: () => undefined,
}));

/**
 * A-288: refused sign-ins are written row by row up to a cap per hour, per
 * network and in all; past it one summary row per hour and key counts them.
 * A success and a refusal that locked an account are always written; with
 * Redis away, every refusal is.
 */
let app: FastifyInstance;

beforeEach(async () => {
  auditClock.now = Date.UTC(2026, 11, 13, 15, 59, 59, 999);
  app = await buildApp();
  await cleanDatabase();
  await resetLoginCapCountersForTest();
  setLoginCapLimitsForTest(null);
  await registerAdmin(app);
});

afterEach(async () => {
  vi.restoreAllMocks();
  setLoginCapLimitsForTest(null);
  setLoginCapCounterForTest(null);
  await resetLoginCapCountersForTest();
  await app.close();
});

afterAll(async () => {
  await prisma.$disconnect();
  await closeRedis();
});

/** A sign-in from one address; each from its own, so the route's rate limit
 *  per address (5 a minute) and the lock per address and name stay out. */
const signIn = (ip: string, username: string, password: string) =>
  app.inject({ method: 'POST', url: '/api/auth/login', remoteAddress: ip, payload: { username, password } });

const refusals = () =>
  prisma.adminAuditEvent.findMany({ where: { action: 'auth.login', outcome: 'refused' }, orderBy: { id: 'asc' } });

describe('refused sign-ins past the cap of their hour', () => {
  it('25 from one /24: 20 rows and a summary of 5, with the network', async () => {
    expect(ADMIN_AUDIT_LOGIN_REFUSAL_CAP.perNetwork).toBe(20);
    for (let i = 1; i <= 25; i++) {
      expect((await signIn(`203.0.113.${i}`, 'nobody', 'x')).statusCode).toBe(401);
    }
    const rows = await refusals();
    const summaries = rows.filter((r) => (r.detail as { suppressed?: number }).suppressed !== undefined);
    expect(rows.length - summaries.length).toBe(20);
    expect(summaries).toHaveLength(1);
    expect(summaries[0]).toMatchObject({
      actorKind: 'anonymous',
      targetLabel: '203.0.113.0/24',
      sourceNetwork: '203.0.113.0/24',
    });
    expect((summaries[0]!.detail as { suppressed: number }).suppressed).toBe(5);
  });

  it('past the cap in all, from many networks: a summary under "all", with no network', async () => {
    setLoginCapLimitsForTest({ perNetwork: 20, all: 5, windowSeconds: 3600 });
    for (let i = 1; i <= 8; i++) {
      expect((await signIn(`198.51.${i}.10`, 'nobody', 'x')).statusCode).toBe(401);
    }
    const rows = await refusals();
    const all = rows.filter((r) => r.targetLabel === 'all');
    expect(rows.length - all.length).toBe(5);
    expect(all).toHaveLength(1);
    expect(all[0]!.sourceNetwork).toBeNull();
    expect((all[0]!.detail as { suppressed: number }).suppressed).toBe(3);
  });

  it('a success and a refusal that locks are written past the cap', async () => {
    setLoginCapLimitsForTest({ perNetwork: 1, all: 1, windowSeconds: 3600 });
    expect((await signIn('192.0.2.1', 'nobody', 'x')).statusCode).toBe(401);
    expect((await signIn('192.0.2.2', 'nobody', 'x')).statusCode).toBe(401); // counted, not written
    expect((await signIn('192.0.2.3', 'admin', 'password123')).statusCode).toBe(200);
    await redis.set('auth:fail:192.0.2.4:admin', String(config.LOGIN_LOCKOUT_FAILURES - 1), 'EX', 600);
    expect((await signIn('192.0.2.4', 'admin', 'wrong')).statusCode).toBe(401);
    await redis.del('auth:fail:192.0.2.4:admin');

    const logins = await prisma.adminAuditEvent.findMany({ where: { action: 'auth.login' }, orderBy: { id: 'asc' } });
    expect(logins.some((r) => r.outcome === 'ok')).toBe(true);
    expect(logins.some((r) => (r.detail as { locked?: boolean }).locked === true)).toBe(true);
  });

  // AUDT: the one update the log makes moves detail.suppressed up and nothing
  // else.
  it('a second update of the same hour changes only suppressed', async () => {
    setLoginCapLimitsForTest({ perNetwork: 1, all: 300, windowSeconds: 3600 });
    expect((await signIn('192.0.2.21', 'nobody', 'x')).statusCode).toBe(401);
    expect((await signIn('192.0.2.22', 'nobody', 'x')).statusCode).toBe(401);
    const summaryOf = async () =>
      (await refusals()).filter((r) => (r.detail as { suppressed?: number }).suppressed !== undefined);
    const [first] = await summaryOf();
    expect((first!.detail as { suppressed: number }).suppressed).toBe(1);

    expect((await signIn('192.0.2.23', 'nobody', 'x')).statusCode).toBe(401);
    const after = await summaryOf();
    expect(after).toHaveLength(1);
    const [second] = after;
    expect((second!.detail as { suppressed: number }).suppressed).toBe(2);
    const { detail: d1, ...rest1 } = first!;
    const { detail: d2, ...rest2 } = second!;
    expect(rest2).toEqual(rest1);
    expect((d2 as { windowStart: string }).windowStart).toBe((d1 as { windowStart: string }).windowStart);
  });

  // AUDT, the race: two refusals past the cap at once made two summaries.
  it('two refusals past the cap at once leave one summary with both counted', async () => {
    setLoginCapLimitsForTest({ perNetwork: 1, all: 300, windowSeconds: 3600 });
    expect((await signIn('192.0.2.31', 'nobody', 'x')).statusCode).toBe(401);
    const both = await Promise.all([signIn('192.0.2.32', 'nobody', 'x'), signIn('192.0.2.33', 'nobody', 'x')]);
    expect(both.map((r) => r.statusCode)).toEqual([401, 401]);
    const summaries = (await refusals()).filter((r) => (r.detail as { suppressed?: number }).suppressed !== undefined);
    expect(summaries).toHaveLength(1);
    expect((summaries[0]!.detail as { suppressed: number }).suppressed).toBe(2);
  });

  it('an hour boundary starts a fresh counter and a separate summary', async () => {
    setLoginCapLimitsForTest({ perNetwork: 1, all: 300, windowSeconds: 3600 });
    for (const suffix of [41, 42, 43, 44]) {
      if (suffix === 43) auditClock.now += 1;
      expect((await signIn(`192.0.2.${suffix}`, 'nobody', 'x')).statusCode).toBe(401);
    }
    const rows = await refusals();
    expect(rows).toHaveLength(4);
    const summaries = rows
      .map((row) => row.detail as { windowStart?: string; suppressed?: number })
      .filter((detail) => detail.suppressed !== undefined);
    expect(summaries).toHaveLength(2);
    expect(summaries).toEqual(expect.arrayContaining([
      expect.objectContaining({ windowStart: '2026-12-13T15:00:00.000Z', suppressed: 1 }),
      expect.objectContaining({ windowStart: '2026-12-13T16:00:00.000Z', suppressed: 1 }),
    ]));
  });

  it('with Redis away every refusal is written', async () => {
    setLoginCapLimitsForTest({ perNetwork: 1, all: 1, windowSeconds: 3600 });
    setLoginCapCounterForTest(async () => {
      throw new Error('connect ECONNREFUSED');
    });
    for (let i = 1; i <= 3; i++) {
      expect((await signIn(`192.0.2.${10 + i}`, 'nobody', 'x')).statusCode).toBe(401);
    }
    const rows = await refusals();
    expect(rows).toHaveLength(3);
    expect(rows.every((r) => (r.detail as { suppressed?: number }).suppressed === undefined)).toBe(true);
  });
});
