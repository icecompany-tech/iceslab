import { afterAll, afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { FastifyInstance } from 'fastify';
import { buildApp } from '../../app.js';
import { prisma } from '../../prisma.js';
import { closeRedis } from '../../lib/infra/redis.js';
import { cleanDatabase } from '../../../tests/helpers/db.js';
import { registerAndLogin } from '../../../tests/helpers/auth.js';
import { DEFAULT_TEMPLATE_BODIES, DEFAULT_TEMPLATE_IDS } from '@iceslab/shared/templates.defaults';

const { execFile } = vi.hoisted(() => ({ execFile: vi.fn() }));
vi.mock('node:child_process', async (original) => ({
  ...(await original<typeof import('node:child_process')>()), execFile,
}));

let app: FastifyInstance;
let token: string;
const base = '/api/subscription-templates';
const body = JSON.stringify({ log: { level: 'warn' } });

beforeEach(async () => {
  app = await buildApp();
  await cleanDatabase();
  token = await registerAndLogin(app);
  execFile.mockReset();
  vi.stubEnv('SINGBOX_BIN', 'test-sing-box');
});
afterEach(async () => {
  await app.close();
  vi.unstubAllEnvs();
});
afterAll(async () => {
  await prisma.$disconnect();
  await closeRedis();
});

function request(method: 'GET' | 'POST' | 'PUT', path = '', payload?: object) {
  return app.inject({ method, url: base + path, payload, headers: { authorization: 'Bearer ' + token } });
}
async function create(type: string, name: string, value: string) {
  const res = await request('POST', '', { type, name, body: value, lastCheck: { ok: true } });
  expect(res.statusCode).toBe(201);
  return res.json();
}
async function list(id: string) {
  const res = await request('GET');
  expect(res.statusCode).toBe(200);
  return res.json().templates.find((t: { id: string }) => t.id === id);
}
function resultOfCore(error: Error | null) {
  execFile.mockImplementation((_file, _args, _opts, callback) => callback(error, '', ''));
}

describe('template check status follows the exact current document', () => {
  it('previews the saved revision without running a core or changing its check status', async () => {
    const id = DEFAULT_TEMPLATE_IDS.singbox;
    const initial = await list(id);
    const preview = await request('GET', '/' + id + '/preview');
    expect(preview.statusCode).toBe(200);
    expect(preview.headers['cache-control']).toBe('no-store');
    expect(preview.json().currentRevision).toBe(initial.currentRevision);
    expect(initial.isBuiltIn).toBe(true);
    expect(execFile).not.toHaveBeenCalled();
    expect((await list(id)).lastCheck).toBeNull();
    resultOfCore(null);
    const check = await request('POST', '/dry-run', { type: 'singbox', body: initial.body });
    expect(preview.json().rendered).toBe(check.json().rendered);
    expect((await request('PUT', '/' + id, { body, expectedCurrentRevision: initial.currentRevision })).statusCode).toBe(200);
    expect((await list(id)).isBuiltIn).toBe(false);
    expect((await request('GET', '/' + id + '/preview')).json().currentRevision).toBe(initial.currentRevision + 1);
  });

  it('distinguishes no run from no core and keeps a draft check after save and reload', async () => {
    const defaultId = DEFAULT_TEMPLATE_IDS.mihomo;
    expect((await list(defaultId)).lastCheck).toBeNull();
    const draft = await request('POST', '/dry-run', { type: 'mihomo', body, lastCheck: { ok: true } });
    expect(draft.statusCode).toBe(200);
    expect(draft.json().check.ok).toBeNull();
    const checked = await create('mihomo', 'draft', body);
    const space = await create('mihomo', 'same-with-space', body + '\n');
    const parse = await create('singbox', 'another-type', body);
    expect((await list(checked.id)).lastCheck).toEqual({ ok: null });
    expect((await list(checked.id)).lastCheck).toEqual({ ok: null });
    expect((await list(space.id)).lastCheck).toBeNull();
    expect((await list(parse.id)).lastCheck).toBeNull();
    expect((await list(defaultId)).lastCheck).toBeNull();
    expect(execFile).not.toHaveBeenCalled();
    expect(await prisma.subscriptionTemplateCheck.count()).toBe(1);
  });

  it('persists the core verdict rather than the warning and only restores the matching result', async () => {
    resultOfCore(null);
    const dry = await request('POST', '/dry-run', { type: 'singbox', body });
    expect(dry.statusCode).toBe(200);
    expect(dry.json()).toMatchObject({ ok: false, check: { ok: true } });
    expect(execFile).toHaveBeenCalledOnce();
    const { id } = await create('singbox', 'checked', body);
    expect((await list(id)).lastCheck).toEqual({ ok: true });

    expect((await request('PUT', '/' + id, { name: 'renamed' })).statusCode).toBe(200);
    expect((await list(id)).lastCheck).toEqual({ ok: true });
    expect((await request('PUT', '/' + id, { body: body + '\n', lastCheck: { ok: true } })).statusCode).toBe(200);
    expect((await list(id)).lastCheck).toBeNull();

    resultOfCore(Object.assign(new Error('rejected synthetic frame'), { code: 1 }));
    const rejected = await request('POST', '/dry-run', { type: 'singbox', body: body + '\n' });
    expect(rejected.json()).toMatchObject({ ok: false, check: { ok: false } });
    expect((await list(id)).lastCheck).toEqual({ ok: false });

    const restored = await request('POST', '/' + id + '/revisions/1/restore', { expectedCurrentRevision: 3 });
    expect(restored.statusCode).toBe(200);
    expect((await list(id)).lastCheck).toEqual({ ok: true });
    expect(execFile).toHaveBeenCalledTimes(2);
    expect(await prisma.subscriptionTemplateCheck.count()).toBe(2);
  });

  it('records no verdict for a failed launch while preserving the overall refusal', async () => {
    const { id } = await create('singbox', 'unchecked', body);
    resultOfCore(null);
    const first = await request('POST', '/dry-run', { type: 'singbox', body });
    expect(first.json().check.ok).toBe(true);
    expect((await list(id)).lastCheck).toEqual({ ok: true });
    resultOfCore(Object.assign(new Error('cannot start test checker'), { code: 'ENOENT' }));
    const dry = await request('POST', '/dry-run', { type: 'singbox', body });
    expect(dry.json()).toMatchObject({ ok: false, check: { ok: null } });
    expect((await list(id)).lastCheck).toEqual({ ok: null });
    const invalid = await request('POST', '/dry-run', { type: 'singbox', body: 'not JSON' });
    expect(invalid.statusCode).toBe(400);
    expect(execFile).toHaveBeenCalledTimes(2);
    expect(await prisma.subscriptionTemplateCheck.count()).toBe(1);
  });

  it('keeps one latest result per hash and retains active and built-in bodies during pruning', async () => {
    const { id } = await create('mihomo', 'active', body);
    const defaultId = DEFAULT_TEMPLATE_IDS.mihomo;
    await request('POST', '/dry-run', { type: 'mihomo', body });
    await request('POST', '/dry-run', { type: 'mihomo', body: DEFAULT_TEMPLATE_BODIES.mihomo });
    await request('POST', '/dry-run', { type: 'mihomo', body });
    expect(await prisma.subscriptionTemplateCheck.count()).toBe(2);

    // Seed a crowded draft cache, then let the normal dry-run prune it.
    await prisma.subscriptionTemplateCheck.createMany({
      data: Array.from({ length: 66 }, (_, i) => ({
        type: 'mihomo', bodyHash: i.toString(16).padStart(64, '0'), checkedAt: new Date(2_000_000_000_000 + i),
      })),
    });
    expect((await request('POST', '/dry-run', { type: 'mihomo', body: body + ' ' })).statusCode).toBe(200);
    expect(await prisma.subscriptionTemplateCheck.count({ where: { type: 'mihomo' } })).toBe(66);
    expect((await list(id)).lastCheck).toEqual({ ok: null });
    expect((await list(defaultId)).lastCheck).toEqual({ ok: null });

    expect((await request('PUT', '/' + defaultId, { body: 'proxies: []\n' })).statusCode).toBe(200);
    expect((await list(defaultId)).lastCheck).toBeNull();
    expect((await request('POST', '/' + defaultId + '/restore-default')).statusCode).toBe(200);
    expect((await list(defaultId)).lastCheck).toEqual({ ok: null });
  });
});
