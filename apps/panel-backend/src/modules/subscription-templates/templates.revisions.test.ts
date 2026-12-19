import { afterAll, afterEach, beforeEach, describe, expect, it } from 'vitest';
import type { FastifyInstance, HTTPMethods } from 'fastify';
import { buildApp } from '../../app.js';
import { prisma } from '../../prisma.js';
import { closeRedis } from '../../lib/infra/redis.js';
import { cleanDatabase } from '../../../tests/helpers/db.js';
import { DEFAULT_ADMIN, loginAdmin, registerAndLogin } from '../../../tests/helpers/auth.js';
import { DEFAULT_TEMPLATE_BODIES, DEFAULT_TEMPLATE_IDS } from '@iceslab/shared/templates.defaults';
import { invalidateTemplateCache } from './templates.service.js';

let app: FastifyInstance;
let session: string;
const base = '/api/subscription-templates';
const frame = (level: string) => JSON.stringify({
  log: { level },
  outbounds: [{ type: 'selector', tag: 'S', outbounds: [] }],
  route: { final: 'S' },
});
const beforeBody = frame('error') + '\r\n';
const afterBody = frame('debug');

beforeEach(async () => {
  app = await buildApp();
  await cleanDatabase();
  invalidateTemplateCache();
  session = await registerAndLogin(app);
});
afterEach(async () => { await app.close(); });
afterAll(async () => { await prisma.$disconnect(); await closeRedis(); });

const request = (method: HTTPMethods, url: string, payload?: object, token = session) =>
  app.inject({ method, url, payload, headers: token ? { authorization: 'Bearer ' + token } : {} });

async function create(name = 'synthetic-frame', body = beforeBody) {
  const res = await request('POST', base, { name, body, type: 'singbox' });
  expect(res.statusCode).toBe(201);
  return res.json() as { id: string; name: string; body: string; currentRevision: number };
}
async function current(id: string) {
  const res = await request('GET', base);
  expect(res.statusCode).toBe(200);
  return res.json().templates.find((t: { id: string }) => t.id === id);
}

describe('subscription template revisions through Fastify', () => {
  it('gives an old row a baseline, then keeps exact editor and diff documents', async () => {
    const old = await prisma.subscriptionTemplate.create({
      data: { type: 'singbox', name: 'old-frame', body: beforeBody },
    });
    const path = base + '/' + old.id;
    expect(await current(old.id)).toMatchObject({ currentRevision: 1, name: old.name, body: beforeBody });
    const initial = (await request('GET', path + '/revisions')).json();
    expect(initial).toEqual({
      currentRevision: 1, nextBefore: null,
      revisions: [{ revision: 1, kind: 'baseline', createdAt: old.updatedAt.toISOString(), actor: null, restoredFrom: null, isBuiltIn: false }],
    });
    expect((await request('PUT', path, { name: 'new-frame', body: afterBody, expectedCurrentRevision: 1 })).statusCode).toBe(200);
    expect(await current(old.id)).toMatchObject({ currentRevision: 2, name: 'new-frame', body: afterBody });
    const diff = await request('GET', path + '/revisions/1/diff');
    expect(diff.headers['cache-control']).toBe('no-store');
    expect(diff.json()).toEqual({
      currentRevision: 2, targetRevision: 1,
      before: { name: 'new-frame', body: afterBody, isBuiltIn: false },
      after: { name: 'old-frame', body: beforeBody, isBuiltIn: false },
    });
    const list = (await request('GET', path + '/revisions?before=2')).json();
    expect(list.revisions.map((r: { revision: number }) => r.revision)).toEqual([1]);
    expect((await request('GET', path + '/revisions/999/diff')).json()).toMatchObject({ error: 'TEMPLATE_REVISION_NOT_FOUND', currentRevision: 2 });
  });


  it('returns the new revision and body on successive saves and on the Default reset', async () => {
    const made = await create();
    const path = base + '/' + made.id;
    expect(made).toMatchObject({ name: 'synthetic-frame', body: beforeBody, currentRevision: 1 });
    const first = await request('PUT', path, { body: afterBody, expectedCurrentRevision: made.currentRevision });
    expect(first.statusCode).toBe(200);
    expect(first.json()).toMatchObject({ currentRevision: 2, name: made.name, body: afterBody });
    const second = await request('PUT', path, { name: 'renamed-frame', expectedCurrentRevision: first.json().currentRevision });
    expect(second.statusCode).toBe(200);
    expect(second.json()).toMatchObject({ currentRevision: 3, name: 'renamed-frame', body: afterBody });
    expect(await current(made.id)).toMatchObject(second.json());

    const defaultPath = base + '/' + DEFAULT_TEMPLATE_IDS.singbox;
    const changed = await request('PUT', defaultPath, { body: afterBody, expectedCurrentRevision: 1 });
    expect(changed.json()).toMatchObject({ currentRevision: 2, name: 'Default', body: afterBody });
    const reset = await request('POST', defaultPath + '/restore-default', { expectedCurrentRevision: changed.json().currentRevision });
    expect(reset.statusCode).toBe(200);
    expect(reset.json()).toMatchObject({ currentRevision: 3, name: 'Default', body: DEFAULT_TEMPLATE_BODIES.singbox });
  });

  it('uses the saved revision of a second operator and counts a confirmed rollback once', async () => {
    const made = await create();
    const path = base + '/' + made.id;
    const restore = path + '/revisions/1/restore';
    expect((await request('PUT', path, { body: afterBody })).statusCode).toBe(200);
    const actor = await prisma.adminUser.findFirstOrThrow({ where: { username: DEFAULT_ADMIN.username } });
    const other = { username: 'other-admin', password: DEFAULT_ADMIN.password };
    await prisma.adminUser.create({ data: { username: other.username, passwordHash: actor.passwordHash } });
    const tokenB = await loginAdmin(app, other);
    const selected = (await request('GET', path + '/revisions/1/diff')).json();
    expect((await request('PUT', path, { body: frame('warn'), expectedCurrentRevision: 2 }, tokenB)).statusCode).toBe(200);
    const stale = await request('POST', restore, { expectedCurrentRevision: selected.currentRevision });
    expect(stale.statusCode).toBe(409);
    expect(stale.json()).toEqual({ error: 'TEMPLATE_REVISION_CONFLICT', currentRevision: 3 });
    const tries = await Promise.all([
      request('POST', restore, { expectedCurrentRevision: 3 }),
      request('POST', restore, { expectedCurrentRevision: 3 }, tokenB),
    ]);
    expect(tries.map((res) => res.statusCode).sort()).toEqual([200, 409]);
    const winner = tries[0].statusCode === 200 ? DEFAULT_ADMIN.username : other.username;
    expect(tries.find((res) => res.statusCode === 200)?.json()).toMatchObject({
      currentRevision: 4, template: { body: beforeBody },
    });
    expect((await request('POST', restore, { expectedCurrentRevision: 3 })).json()).toEqual({
      error: 'TEMPLATE_REVISION_CONFLICT', currentRevision: 4,
    });
    const history = (await request('GET', path + '/revisions')).json();
    expect(history.revisions.map((r: { revision: number }) => r.revision)).toEqual([4, 3, 2, 1]);
    expect(history.revisions[0]).toMatchObject({ kind: 'restored', restoredFrom: 1, actor: { type: 'admin', name: winner } });
    expect(history.revisions[1]).toMatchObject({ kind: 'updated', actor: { type: 'admin', name: other.username } });
    expect(await current(made.id)).toMatchObject({ currentRevision: 4, body: beforeBody });
  });

  it('keeps a Default history and restores both native and saved delivery after a warm read', async () => {
    const user = (await request('POST', '/api/users', { username: 'revision-user' })).json();
    const node = (await request('POST', '/api/nodes', { name: 'revision-node', address: 'revision.example.test', protocol: 'hysteria' })).json();
    const profile = (await request('POST', '/api/profiles', { name: 'revision-profile', protocol: 'hysteria', config: {} })).json();
    expect((await request('POST', '/api/bindings', { nodeId: node.id, profileId: profile.id, port: 443 })).statusCode).toBe(201);
    const delivery = async () => {
      const response = await app.inject({ url: '/sub/' + user.subscriptionToken + '?format=singbox' });
      expect(response.statusCode).toBe(200);
      return response;
    };
    const original = await delivery();
    const id = DEFAULT_TEMPLATE_IDS.singbox;
    const path = base + '/' + id;
    expect(await current(id)).toMatchObject({ currentRevision: 1, body: DEFAULT_TEMPLATE_BODIES.singbox });
    const races = await Promise.all([
      request('PUT', path, { body: afterBody, expectedCurrentRevision: 1 }),
      request('PUT', base + '/' + id.toUpperCase(), { body: afterBody, expectedCurrentRevision: 1 }),
    ]);
    expect(races.map((res) => res.statusCode).sort()).toEqual([200, 409]);
    const edited = await delivery();
    expect(edited.json().log.level).toBe('debug');
    expect(edited.json().outbounds.find((outbound: { tag: string }) => outbound.tag === 'S').outbounds).toHaveLength(1);
    expect((await request('POST', path + '/restore-default', { expectedCurrentRevision: 2 })).statusCode).toBe(200);
    expect((await delivery()).body === original.body).toBe(true);
    expect(await current(id)).toMatchObject({ currentRevision: 3, body: DEFAULT_TEMPLATE_BODIES.singbox });
    const restore = (revision: number, expectedCurrentRevision: number) =>
      request('POST', path + '/revisions/' + revision + '/restore', { expectedCurrentRevision });
    expect((await restore(2, 3)).statusCode).toBe(200);
    expect((await delivery()).body === edited.body).toBe(true);
    expect((await restore(1, 4)).statusCode).toBe(200);
    expect((await delivery()).body === original.body).toBe(true);
    expect(await prisma.subscriptionTemplate.count({ where: { id } })).toBe(0);
    expect((await request('GET', path + '/revisions')).json().revisions.map((r: { kind: string }) => r.kind))
      .toEqual(['restored', 'restored', 'default_restored', 'updated', 'baseline']);
  });

  it('blocks API tokens from historical reads and writes while counting old token writes', async () => {
    const made = await create();
    const path = base + '/' + made.id;
    const tokens = await Promise.all([
      request('POST', '/api/api-tokens', { name: 'revision-automation', scopes: ['subscription-templates:read', 'subscription-templates:write'] }),
      request('POST', '/api/api-tokens', { name: 'revision-full', scopes: ['*'] }),
    ]);
    for (const result of tokens) expect(result.statusCode).toBe(201);
    expect((await request('PUT', path, { body: afterBody }, tokens[0].json().token)).statusCode).toBe(200);
    const paths = [
      ['GET', path + '/revisions', undefined],
      ['GET', path + '/revisions/1/diff', undefined],
      ['POST', path + '/revisions/1/restore', { expectedCurrentRevision: 2 }],
    ] as const;
    for (const [method, url, payload] of paths) {
      expect((await request(method, url, payload, '')).statusCode).toBe(401);
      for (const result of tokens) {
        const blocked = await request(method, url, payload, result.json().token);
        expect(blocked.statusCode).toBe(403);
        expect(blocked.json()).toEqual({ error: 'TEMPLATE_HISTORY_ADMIN_ONLY' });
      }
    }
    const history = (await request('GET', path + '/revisions')).json();
    expect(history.revisions[0]).toMatchObject({ revision: 2, actor: { type: 'apiToken', name: 'revision-automation' } });
    expect(history.revisions.every((r: object) => !('body' in r))).toBe(true);
    expect((await request('DELETE', path)).statusCode).toBe(204);
    expect(await prisma.subscriptionTemplateRevision.count({ where: { templateId: made.id } })).toBe(0);
    expect((await request('GET', path + '/revisions')).statusCode).toBe(404);
  });

  it('keeps editor and history unchanged after invalid, conflicting or failed writes', async () => {
    const made = await create('old-name');
    const path = base + '/' + made.id;
    expect((await request('PUT', path, { name: 'new-name', body: afterBody })).statusCode).toBe(200);
    expect((await request('PUT', path, { body: 'not JSON' })).statusCode).toBe(400);
    const other = await create('old-name');
    const restore = () => request('POST', path + '/revisions/1/restore', { expectedCurrentRevision: 2 });
    const conflict = await restore();
    expect(conflict.statusCode).toBe(409);
    expect(conflict.json().error).toBe('TEMPLATE_NAME_TAKEN');
    expect((await request('DELETE', base + '/' + other.id)).statusCode).toBe(204);

    // Fail the snapshot insert after the live template has been updated.
    await prisma.$executeRaw`ALTER TABLE subscription_template_revisions
      ADD CONSTRAINT test_reject_restore CHECK (kind <> 'restored') NOT VALID`;
    try {
      expect((await restore()).statusCode).toBe(500);
    } finally {
      await prisma.$executeRaw`ALTER TABLE subscription_template_revisions DROP CONSTRAINT test_reject_restore`;
    }
    expect(await current(made.id)).toMatchObject({ name: 'new-name', currentRevision: 2, body: afterBody });
    expect(await prisma.subscriptionTemplateRevision.count({ where: { templateId: made.id } })).toBe(2);
    expect((await restore()).statusCode).toBe(200);
  });

  it('never pairs an editor snapshot with another revision during concurrent reads', async () => {
    const made = await create('snapshot', '{}');
    const path = base + '/' + made.id;
    const write = async () => {
      for (let revision = 2; revision <= 6; revision++) {
        expect((await request('PUT', path, { body: JSON.stringify({ revision }), expectedCurrentRevision: revision - 1 })).statusCode).toBe(200);
      }
    };
    const read = async () => {
      for (let i = 0; i < 6; i++) {
        const dto = await current(made.id);
        expect(JSON.parse(dto.body).revision ?? 1).toBe(dto.currentRevision);
      }
    };
    await Promise.all([write(), read(), read()]);
  });
});
