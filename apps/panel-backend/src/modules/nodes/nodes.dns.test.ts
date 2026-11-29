import { describe, it, expect, beforeEach, afterEach, afterAll } from 'vitest';
import type { FastifyInstance } from 'fastify';
import { buildApp } from '../../app.js';
import { prisma } from '../../prisma.js';
import { closeRedis } from '../../lib/infra/redis.js';
import { cleanDatabase } from '../../../tests/helpers/db.js';
import { registerAndLogin } from '../../../tests/helpers/auth.js';
import { applyInboundsRequestForNode } from '../inbounds/inbounds.queue.js';

/**
 * Э3 F on the panel side: the NODE names the resolver its users get.
 *
 * It shipped on the profile first and moved here, because every core we render
 * to keeps one dns section per PROCESS and the process is one per node. On the
 * profile it needed a conflict check at every save and a refusal on the node;
 * both are gone, and the tests that covered them are gone with them.
 *
 * What can still go wrong quietly is pinned below: the setting can be dropped on
 * the way (Zod strips what the schema does not declare, which is exactly how
 * realityMode was lost once), and a changed resolver can fail to reach the node
 * at all, which looks like a saved setting that simply does nothing.
 */
let app: FastifyInstance;
let token: string;
let seq = 0;

beforeEach(async () => {
  app = await buildApp();
  await cleanDatabase();
  token = await registerAndLogin(app);
  seq = 0;
});

afterEach(async () => {
  await app.close();
});

afterAll(async () => {
  await prisma.$disconnect();
  await closeRedis();
});

const auth = () => ({ authorization: `Bearer ${token}` });

const YANDEX = {
  servers: [
    {
      address: '77.88.8.8',
      domains: ['geosite:category-ru'],
      expectIps: ['geoip:ru'],
      skipFallback: true,
    },
    { address: '8.8.8.8' },
  ],
  queryStrategy: 'UseIPv4',
};

const CLOUDFLARE = { servers: [{ address: '1.1.1.1' }] };

/** What the schema stores: it fills the optional halves of every server, so a
 *  literal written the short way is not what comes back. Comparing against the
 *  short form would pass today and break the moment a default is added. */
function stored(dns: { servers: Record<string, unknown>[]; queryStrategy?: string }) {
  return {
    ...dns,
    servers: dns.servers.map((s) => ({
      domains: [],
      expectIps: [],
      skipFallback: false,
      ...s,
    })),
  };
}

async function makeNode(dns?: unknown, expected = 201) {
  seq += 1;
  const res = await app.inject({
    method: 'POST',
    url: '/api/nodes',
    headers: auth(),
    payload: {
      name: `dns-node-${seq}`,
      address: `dns-${seq}.test`,
      protocol: 'xray',
      ...(dns ? { dns } : {}),
    },
  });
  expect(res.statusCode, res.body).toBe(expected);
  return JSON.parse(res.body);
}

async function editNode(id: string, payload: unknown, expected = 200) {
  const res = await app.inject({
    method: 'PUT',
    url: `/api/nodes/${id}`,
    headers: auth(),
    payload: payload as Record<string, unknown>,
  });
  expect(res.statusCode, res.body).toBe(expected);
  return JSON.parse(res.body);
}

describe('a node names its resolver', () => {
  it('keeps the whole setting through the schema', async () => {
    // Zod strips undeclared keys, and that is how realityMode was silently lost
    // once: the wire, the node and the subscription all read it, and only the
    // schema did not know about it.
    const node = await makeNode(YANDEX);
    expect(node.dns).toEqual(stored(YANDEX));
  });

  it('defaults to naming nobody, which is what every node does today', async () => {
    const node = await makeNode();
    expect(node.dns).toBeNull();
  });

  it('refuses a resolver with no servers rather than storing an empty section', async () => {
    // xray refuses such a config, and it refuses configs WHOLE: it would take
    // the node's inbounds down with it.
    await makeNode({ servers: [] }, 400);
  });

  it('reports the same revision on the list, editor and sync-status as soon as a resolver changes', async () => {
    const { id } = await makeNode();
    const confirmed = new Date(Date.now() - 60_000);
    await prisma.node.update({ where: { id }, data: { desiredRevision: 7n, appliedRevision: 7n, lastInboundSyncAt: confirmed, status: 'online' } });
    const read = async (url: string) => (await app.inject({ url, headers: auth() })).json();
    const write = await app.inject({ method: 'PUT', url: '/api/nodes/' + id + '/dns', headers: auth(), payload: { dns: YANDEX } });
    expect(write.statusCode).toBe(200);
    const pending = write.json().configSync;
    expect(pending).toMatchObject({ applied: false, online: true, lastInboundSyncAt: confirmed.toISOString() });
    expect((await read('/api/nodes')).nodes.find((n: { id: string }) => n.id === id).configSync).toEqual(pending);
    expect(await read('/api/nodes/' + id + '/sync-status')).toMatchObject(pending);
    const saved = await prisma.node.findUniqueOrThrow({ where: { id } });
    expect(saved.desiredRevision).toBe(8n);
    // The same resolver read from JSONB may have its keys in a different order.
    await editNode(id, { dns: YANDEX });
    expect((await prisma.node.findUniqueOrThrow({ where: { id } })).desiredRevision).toBe(8n);
    await prisma.node.update({ where: { id }, data: { appliedRevision: 8n, lastInboundSyncAt: new Date(), status: 'unreachable' } });
    const after = (await read('/api/nodes')).nodes.find((n: { id: string }) => n.id === id).configSync;
    expect(after).toMatchObject({ applied: true, online: false });
    expect(await read('/api/nodes/' + id + '/sync-status')).toMatchObject(after);
  });

  it('can be changed and cleared', async () => {
    const node = await makeNode(YANDEX);
    const changed = await editNode(node.id, { dns: CLOUDFLARE });
    expect(changed.dns).toEqual(stored(CLOUDFLARE));
    const cleared = await editNode(node.id, { dns: null });
    expect(cleared.dns).toBeNull();
  });
});

describe('the push tells the node about it', () => {
  it('carries the resolver next to the inbounds, not inside one', async () => {
    const node = await makeNode(YANDEX);
    const req = await applyInboundsRequestForNode(node.id);
    expect(req?.dns).toEqual(stored(YANDEX));
  });

  it('carries no dns key at all when the node named nobody', async () => {
    // Absent, not an empty section: that is what makes the whole feature inert
    // on every node nobody has set it on.
    const node = await makeNode();
    const req = await applyInboundsRequestForNode(node.id);
    expect(req).not.toBeNull();
    expect(req && 'dns' in req).toBe(false);
  });

  it('drops the key again once the resolver is cleared', async () => {
    const node = await makeNode(YANDEX);
    await editNode(node.id, { dns: null });
    const req = await applyInboundsRequestForNode(node.id);
    expect(req && 'dns' in req).toBe(false);
  });
});
