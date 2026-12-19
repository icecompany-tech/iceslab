import { createHash, randomUUID } from 'node:crypto';
import { describe, it, expect, beforeAll, afterAll } from 'vitest';
import { buildApp } from '../../app.js';
import { prisma } from '../../prisma.js';
import { cleanDatabase } from '../../../tests/helpers/db.js';
import { registerAndLogin } from '../../../tests/helpers/auth.js';

describe('operator core catalogue', () => {
  let app: Awaited<ReturnType<typeof buildApp>>;
  let headers: { authorization: string };
  const url = '/api/core-releases';
  beforeAll(async () => {
    app = await buildApp();
    await cleanDatabase();
    headers = { authorization: 'Bearer ' + await registerAndLogin(app) };
  });
  afterAll(async () => { await app.close(); await prisma.$disconnect(); });

  it('preserves an isolated source and counts the selected catalogue on active nodes', async () => {
    const input = { name: 'Xray Lab', adapter: 'xray', source: 'github', repository: 'example-lab/xray' };
    expect((await app.inject({ method: 'POST', url, payload: input })).statusCode).toBe(401);
    const created = await app.inject({ method: 'POST', url, headers, payload: input });
    expect(created.statusCode).toBe(201);
    const { id } = created.json();
    expect(created.json()).toMatchObject({ source: 'github', versions: [], capabilities: { github: true, upload: false } });
    const [legacy, assigned, deleted] = ['legacy', 'assigned', 'deleted'].map(name => ({
      name: 'catalog-' + name, address: name + '.invalid', protocol: 'xray', heartbeatSecret: Buffer.alloc(32),
    }));
    await prisma.node.createMany({ data: [
      { ...legacy!, intendedEngines: [] },
      { ...assigned!, intendedEngines: ['xray', 'hysteria'], coreVersions: { xray: id + '@26.3.27' } },
      { ...deleted!, intendedEngines: ['xray'], deletedAt: new Date() },
    ] });
    const rows = (await app.inject({ url: url + '?lang=en', headers })).json();
    expect(rows).toContainEqual(expect.objectContaining({ id, name: 'Xray Lab', sources: ['example-lab/xray'], nodeCount: 1 }));
    expect(rows).toContainEqual(expect.objectContaining({ id: 'xray', nodeCount: 1 }));
    expect(rows).toContainEqual(expect.objectContaining({ id: 'hysteria', nodeCount: 1 }));
    for (const name of ['xRaY laB ', 'Xray']) {
      expect((await app.inject({ method: 'POST', url, headers, payload: { ...input, name } })).statusCode).toBe(409);
    }
  });

  it('serves wizard choices to signed-in operators and refuses a full API token', async () => {
    const secret = 'icp_' + randomUUID();
    await prisma.apiToken.create({ data: {
      name: 'fixture-catalog', tokenHash: createHash('sha256').update(secret).digest('hex'), scopes: ['*'],
    } });
    const apiAuth = { authorization: 'Bearer ' + secret };
    for (const path of [url, url + '/hysteria/choices', url + '/xray/choices', url + '/singbox/choices']) {
      expect((await app.inject({ url: path, headers })).statusCode).toBe(200);
      expect((await app.inject({ url: path, headers: apiAuth })).statusCode).toBe(403);
    }
  });

  it('validates source and adapter before creating an entry', async () => {
    const add = (source: string, extra: Record<string, string>) => app.inject({
      method: 'POST', url, headers, payload: { name: 'Private builds', adapter: 'xray', source, ...extra },
    });
    for (const extra of [{}, { repository: 'https://example.org/download' }, { repository: 'org/..' }]) {
      expect((await add('github', extra as Record<string, string>)).statusCode).toBe(400);
    }
    expect((await add('custom', { repository: 'owner/project' })).statusCode).toBe(400);
    expect((await add('custom', { adapter: 'unknown' })).statusCode).toBe(400);
    const saved = await add('custom', {});
    expect(saved.statusCode).toBe(201);
    expect(saved.json()).toMatchObject({ sources: [], capabilities: { upload: true, github: false } });
    expect((await app.inject({ method: 'POST', url: url + '/' + saved.json().id + '/custom', headers, payload: {} })).statusCode).toBe(400);
    expect((await app.inject({ method: 'POST', url: url + '/xray/custom', headers, payload: {} })).statusCode).toBe(409);
  });
});
