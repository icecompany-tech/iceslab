import { describe, it, expect, beforeEach, afterEach, afterAll } from 'vitest';
import type { FastifyInstance } from 'fastify';
import { buildApp } from '../../app.js';
import { prisma } from '../../prisma.js';
import { closeRedis } from '../../lib/infra/redis.js';
import { cleanDatabase } from '../../../tests/helpers/db.js';
import { registerAdmin, registerAndLogin } from '../../../tests/helpers/auth.js';

let app: FastifyInstance;

beforeEach(async () => {
  app = await buildApp();
  await cleanDatabase();
});

afterEach(async () => {
  await app.close();
});

afterAll(async () => {
  await prisma.$disconnect();
  await closeRedis();
});

describe('POST /api/auth/register', () => {
  it('creates the first admin and returns 201', async () => {
    const res = await app.inject({
      method: 'POST',
      url: '/api/auth/register',
      payload: { username: 'admin', password: 'password123' },
    });

    expect(res.statusCode).toBe(201);
    const body = JSON.parse(res.body);
    expect(body.username).toBe('admin');
    expect(body.role).toBe('admin');
    expect(body).not.toHaveProperty('passwordHash');
  });

  it('returns 403 when an admin already exists', async () => {
    await registerAdmin(app);

    const res = await app.inject({
      method: 'POST',
      url: '/api/auth/register',
      payload: { username: 'second', password: 'password123' },
    });

    expect(res.statusCode).toBe(403);
    expect(JSON.parse(res.body).error).toBe('REGISTRATION_DISABLED');
  });

  it('returns 400 on invalid payload', async () => {
    const res = await app.inject({
      method: 'POST',
      url: '/api/auth/register',
      payload: { username: 'x', password: 'short' },
    });

    expect(res.statusCode).toBe(400);
    expect(JSON.parse(res.body).error).toBe('VALIDATION_ERROR');
  });
});

describe('POST /api/auth/login', () => {
  it('returns admin and JWT on valid credentials', async () => {
    await registerAdmin(app);

    const res = await app.inject({
      method: 'POST',
      url: '/api/auth/login',
      payload: { username: 'admin', password: 'password123' },
    });

    expect(res.statusCode).toBe(200);
    const body = JSON.parse(res.body);
    expect(body.admin.username).toBe('admin');
    expect(typeof body.token).toBe('string');
    expect(body.token.split('.')).toHaveLength(3);
  });

  it('returns 401 on wrong password', async () => {
    await registerAdmin(app);

    const res = await app.inject({
      method: 'POST',
      url: '/api/auth/login',
      payload: { username: 'admin', password: 'wrong' },
    });

    expect(res.statusCode).toBe(401);
    expect(JSON.parse(res.body).error).toBe('INVALID_CREDENTIALS');
  });

  it('returns 401 for unknown username', async () => {
    const res = await app.inject({
      method: 'POST',
      url: '/api/auth/login',
      payload: { username: 'ghost', password: 'whatever' },
    });

    expect(res.statusCode).toBe(401);
  });
});

describe('GET /api/auth/status', () => {
  it('reports registration enabled when no admins exist', async () => {
    const res = await app.inject({ method: 'GET', url: '/api/auth/status' });
    expect(res.statusCode).toBe(200);
    const body = JSON.parse(res.body);
    expect(body.authentication.password.enabled).toBe(true);
    expect(body.registration.enabled).toBe(true);
  });

  it('reports registration disabled once an admin exists', async () => {
    await registerAdmin(app);
    const res = await app.inject({ method: 'GET', url: '/api/auth/status' });
    expect(res.statusCode).toBe(200);
    expect(JSON.parse(res.body).registration.enabled).toBe(false);
  });

  it('is publicly accessible (no auth required)', async () => {
    const res = await app.inject({ method: 'GET', url: '/api/auth/status' });
    expect(res.statusCode).toBe(200);
  });
});

describe('GET /api/auth/me', () => {
  it('returns the authenticated admin', async () => {
    const token = await registerAndLogin(app);
    const login = await prisma.adminAuditEvent.findFirstOrThrow({ where: { action: 'auth.login', outcome: 'ok' } });
    const other = await prisma.adminUser.create({
      data: { username: 'other-operator', passwordHash: 'unused', role: 'admin' },
    });
    const event = {
      at: new Date(login.at.getTime() + 1000),
      action: 'auth.login',
      actorKind: 'admin',
      actorLabel: 'operator',
      targetKind: 'admin',
      targetLabel: 'operator',
    };
    await prisma.adminAuditEvent.createMany({ data: [
      { ...event, actorId: other.id, targetId: other.id, outcome: 'ok' },
      { ...event, actorId: login.actorId, targetId: login.targetId, outcome: 'refused' },
    ] });

    const res = await app.inject({
      method: 'GET',
      url: '/api/auth/me',
      headers: { authorization: `Bearer ${token}` },
    });

    expect(res.statusCode).toBe(200);
    expect(JSON.parse(res.body).username).toBe('admin');
    expect(res.json().lastSuccessfulLoginAt).toBe(login.at.toISOString());
  });

  it('reports no sign-in when the log no longer retains that event', async () => {
    const token = await registerAndLogin(app);
    await prisma.adminAuditEvent.deleteMany({ where: { action: 'auth.login', outcome: 'ok' } });
    const res = await app.inject({
      method: 'GET',
      url: '/api/auth/me',
      headers: { authorization: `Bearer ${token}` },
    });

    expect(res.statusCode).toBe(200);
    expect(res.json().lastSuccessfulLoginAt).toBeNull();
  });

  it('returns 401 without a token', async () => {
    const res = await app.inject({ method: 'GET', url: '/api/auth/me' });
    expect(res.statusCode).toBe(401);
  });

  it('returns 401 with a malformed token', async () => {
    const res = await app.inject({
      method: 'GET',
      url: '/api/auth/me',
      headers: { authorization: 'Bearer not-a-jwt' },
    });
    expect(res.statusCode).toBe(401);
  });

  // A-290: a signed token whose sub names no admin is no admin. findFirst
  // drops a filter whose value is undefined, so a token without sub used to
  // come back as the first admin there is.
  it.each([
    ['without sub', { role: 'admin' }],
    ['with an empty sub', { sub: '', role: 'admin' }],
    ['with a sub that is not an id', { sub: 'admin', role: 'admin' }],
    ['with a sub of no admin', { sub: '00000000-0000-4000-8000-000000000000', role: 'admin' }],
  ])('returns 401 for a signed token %s', async (_, payload) => {
    await registerAdmin(app);
    const token = app.jwt.sign(payload as { sub: string; role: string });

    for (const url of ['/api/auth/me', '/api/audit?limit=5']) {
      const res = await app.inject({ method: 'GET', url, headers: { authorization: `Bearer ${token}` } });
      expect(res.statusCode, url).toBe(401);
    }
  });

  it('returns 401 for the token of an admin who was deleted', async () => {
    const token = await registerAndLogin(app);
    await prisma.adminUser.updateMany({ data: { deletedAt: new Date() } });

    const res = await app.inject({
      method: 'GET',
      url: '/api/auth/me',
      headers: { authorization: `Bearer ${token}` },
    });
    expect(res.statusCode).toBe(401);
  });
});
