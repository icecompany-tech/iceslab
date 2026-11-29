import { afterAll, afterEach, beforeEach, describe, expect, it } from 'vitest';
import type { FastifyInstance, HTTPMethods } from 'fastify';
import { buildApp } from '../../app.js';
import { prisma } from '../../prisma.js';
import { closeRedis } from '../../lib/infra/redis.js';
import { cleanDatabase } from '../../../tests/helpers/db.js';
import { registerAndLogin, loginAdmin } from '../../../tests/helpers/auth.js';
import { createAdmin } from '../admin/admin.service.js';
import { requiredScopeFor } from '../auth/scope.hook.js';

let app: FastifyInstance;
let admin: string;
const root = '/api/api-tokens';
const listSquads = 'GET /api/squads';
const readSquad = 'GET /api/squads/:id';
const updateSquad = 'PUT /api/squads/:id';

beforeEach(async () => {
  app = await buildApp();
  await cleanDatabase();
  admin = await registerAndLogin(app);
});
afterEach(async () => { await app.close(); });
afterAll(async () => { await prisma.$disconnect(); await closeRedis(); });

function call(method: HTTPMethods, url: string, token: string, payload?: Record<string, unknown>) {
  return app.inject({ method, url, headers: { authorization: 'Bearer ' + token }, payload });
}
async function issue(body: Record<string, unknown>) {
  const res = await call('POST', root, admin, body);
  expect(res.statusCode).toBe(201);
  expect(res.headers['cache-control']).toBe('no-store');
  return res.json();
}

describe('editing issued tokens and narrowing operations', () => {
  it('publishes real declared operations to operator sessions only', async () => {
    const { token, id } = await issue({ name: 'issued', scopes: ['*'] });
    const result = await call('GET', root + '/operations', admin);
    expect(result.statusCode).toBe(200);
    const { editable, operations, monitoring } = result.json();
    expect(editable).toBe(true);
    const ids = operations.map((op: {id: string}) => op.id);
    expect(ids).toEqual(expect.arrayContaining([listSquads, readSquad, updateSquad, ...monitoring]));
    for (const { id: key, scope } of operations) {
      const [method, url] = key.split(' ');
      expect(app.hasRoute({ method, url }), key).toBe(true);
      expect(requiredScopeFor(method, url), key).toBe(scope);
    }
    for (const key of ['GET /metrics', 'GET /api/audit', 'GET /api/api-tokens', 'GET /api/nodes/:id/chain-secret',
      'GET /api/users/:id/endpoints', 'GET /api/hwid-devices', 'POST /api/nodes/:id/bootstrap/payload',
      'GET /api/subscription-templates/:id/revisions/:revision/diff']) {
      expect(ids).not.toContain(key);
      expect((await call('PUT', root + '/' + id, admin, { operations: [key], expectedRevision: 1 })).statusCode).toBe(400);
    }
    for (const path of [root, root + '/operations', root + '/' + id]) {
      expect((await call('GET', path, token)).statusCode).toBe(403);
      expect((await app.inject({ url: path })).statusCode).toBe(401);
    }
    expect((await call('PUT', root + '/' + id, token, { name: 'new', expectedRevision: 1 })).statusCode).toBe(403);
  });

  it('intersects declared operations and section scopes on every use of the same secret', async () => {
    const { id: squadId } = (await call('POST', '/api/squads', admin, { name: 'synthetic' })).json();
    const { token, id } = await issue({ name: 'reader', scopes: ['squads:read'], operations: [readSquad, updateSquad] });
    const path = root + '/' + id;
    const squad = '/api/squads/' + squadId;
    expect((await call('GET', squad + '?view=1', token)).statusCode).toBe(200);
    expect((await call('GET', '/api/squads', token)).statusCode).toBe(403);
    expect((await call('PUT', squad, token, { name: 'changed' })).statusCode).toBe(403);
    expect((await call('HEAD', squad, token)).statusCode).toBe(403);
    const edited = await call('PUT', path, admin, { name: 'operator', scopes: ['squads:write'], expectedRevision: 1 });
    expect(edited.statusCode).toBe(200);
    expect(edited.json()).toMatchObject({ name: 'operator', revision: 2, operations: [readSquad, updateSquad] });
    for (const field of ['token', 'plaintext', 'tokenHash']) expect(edited.json()).not.toHaveProperty(field);
    expect((await call('GET', squad, token)).statusCode).toBe(403);
    expect((await call('PUT', squad, token, { name: 'changed' })).statusCode).toBe(200);
    expect((await call('GET', squad, admin)).json().name).toBe('changed');
    expect((await call('DELETE', squad, token)).statusCode).toBe(403);
    expect((await call('GET', path, admin)).json()).toMatchObject({ revision: 2, name: 'operator', scopes: ['squads:write'] });
    expect((await call('GET', root, admin)).json().tokens[0]).toMatchObject({ revision: 2, operations: [readSquad, updateSquad] });
    expect((await call('DELETE', path, admin)).statusCode).toBe(204);
    expect((await call('PUT', path, admin, { name: 'x', expectedRevision: 2 })).statusCode).toBe(404);
    expect((await call('PUT', squad, token, { name: 'reused' })).statusCode).toBe(401);
  });

  it('keeps legacy full grants, rejects new empty scopes and supports denying every operation', async () => {
    for (const body of [
      { name: 'unsafe', scopes: [] }, { name: 'implicit', operations: [listSquads] }, { name: 'implicit-full', operations: null },
      { name: 'invalid', scopes: ['squads:read'], operations: ['GET /api/squads/actual-id'] },
    ]) expect((await call('POST', root, admin, body)).statusCode, body.name).toBe(400);
    const { token, id } = await issue({ name: 'legacy' });
    const path = root + '/' + id;
    expect((await call('GET', '/metrics', token)).statusCode).toBe(200);
    expect((await call('PUT', path, admin, { name: 'renamed', expectedRevision: 1 })).json()).toMatchObject({ scopes: [], operations: null, revision: 2 });
    expect((await call('PUT', path, admin, { scopes: [], expectedRevision: 2 })).statusCode).toBe(400);
    const restrict = await call('PUT', path, admin, { operations: [], expectedRevision: 2 });
    expect(restrict.json()).toMatchObject({ scopes: [], operations: [], revision: 3 });
    for (const url of ['/metrics', '/admin/queues', '/api/squads', '/api/system/version']) expect((await call('GET', url, token)).statusCode).toBe(403);
    const allowOne = await call('PUT', path, admin, { scopes: ['*'], operations: [listSquads], expectedRevision: 3 });
    expect(allowOne.statusCode).toBe(200);
    expect((await call('GET', '/api/squads', token)).statusCode).toBe(200);
    expect((await call('GET', '/metrics', token)).statusCode).toBe(403);
    const cleared = await call('PUT', path, admin, { operations: null, expectedRevision: 4 });
    expect(cleared.json().operations).toBeNull();
    expect((await call('GET', '/metrics', token)).statusCode).toBe(200);
    expect((await call('GET', '/api/audit', token)).statusCode).toBe(403);
    const narrowedMonitor = await issue({ name: 'monitor', scopes: ['monitor:read'], operations: ['GET /api/dashboard/overview'] });
    const overview = await call('GET', '/api/dashboard/overview', narrowedMonitor.token);
    expect(overview.statusCode).toBe(200);
    expect(overview.json()).not.toHaveProperty('nodes');
    expect((await call('GET', '/api/system/version', narrowedMonitor.token)).statusCode).toBe(403);
  });

  it('retains server-key redaction when a wildcard is narrowed to one HTTP operation', async () => {
    const marker = 'synthetic-serializer-check';
    const node = await prisma.node.create({ data: {
      name: 'fixture-node', address: 'fixture.test', heartbeatSecret: Buffer.alloc(32, 1),
      lastInboundSyncError: { at: '2026-11-29T00:00:00.000Z', message: 'fixture', serverPrivateKey: marker },
    } });
    const path = '/api/nodes/' + node.id;
    const { token, id } = await issue({ name: 'limited', scopes: ['*'], operations: ['GET /api/nodes/:id'] });
    const selected = await call('GET', path, token);
    expect(selected.statusCode).toBe(200);
    expect(selected.json().lastInboundSyncError).toEqual({ at: '2026-11-29T00:00:00.000Z', message: 'fixture' });
    expect(selected.body).not.toContain(marker);
    expect((await call('GET', path, admin)).json().lastInboundSyncError.serverPrivateKey).toBe(marker);
    expect((await call('PUT', root + '/' + id, admin, { operations: null, expectedRevision: 1 })).statusCode).toBe(200);
    expect((await call('GET', path, token)).json().lastInboundSyncError.serverPrivateKey).toBe(marker);
  });

  it('rejects outdated changes from another operator, lost replies, and occupied names', async () => {
    const other = { username: 'operator-b', password: 'password-token-check-28' };
    await createAdmin(other);
    const secondSession = await loginAdmin(app, other);
    const { id } = await issue({ name: 'first', scopes: ['squads:read'] });
    await issue({ name: 'occupied', scopes: ['squads:read'] });
    const path = root + '/' + id;
    const both = await Promise.all([call('GET', path, admin), call('GET', path, secondSession)]);
    expect(both.map(res => res.json().revision)).toEqual([1, 1]);
    const conflict = await call('PUT', path, admin, { name: 'occupied', expectedRevision: 1 });
    expect(conflict.statusCode).toBe(409);
    const changed = await Promise.all([
      call('PUT', path, admin, { operations: [], expectedRevision: 1 }),
      call('PUT', path, secondSession, { operations: [readSquad], expectedRevision: 1 }),
    ]);
    expect(changed.map(res => res.statusCode).sort()).toEqual([200, 409]);
    expect(changed.find(res => res.statusCode === 409)?.json()).toEqual({ error: 'TOKEN_REVISION_CONFLICT', currentRevision: 2 });
    const current = await call('GET', path, admin);
    expect(current.json().operations).toEqual(changed.find(res => res.statusCode === 200)?.json().operations);
    expect((await call('PUT', path, admin, { scopes: ['*'], expectedRevision: 1 })).statusCode).toBe(409);
    expect((await call('PUT', path, admin, { name: 'new', expectedRevision: 2 })).json().revision).toBe(3);
    const logs = await prisma.adminAuditEvent.findMany({ where: { action: 'apiToken.update', targetId: id } });
    expect(logs.filter(row => row.outcome === 'ok')).toHaveLength(2);
    expect(logs.filter(row => row.outcome === 'refused')).toHaveLength(3);
  });
});
