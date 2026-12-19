import { afterAll, afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { FastifyInstance } from 'fastify';
import { createServer } from 'node:https';
import type { AddressInfo } from 'node:net';
import type { AddUserRequest, AddUsersRequest, ApplyInboundsRequest } from '@iceslab/shared';
import { buildApp } from '../../app.js';
import { prisma } from '../../prisma.js';
import { closeRedis, redis } from '../../lib/infra/redis.js';
import { cleanDatabase } from '../../../tests/helpers/db.js';
import { registerAndLogin } from '../../../tests/helpers/auth.js';
import { bootstrapCa } from '../keygen/keygen.service.js';
import { generateNodeCert } from '../keygen/keygen.crypto.js';
import { closeNodeTransport, NodeTransport, NodeRequestError, type ConfirmedRosterScope } from '../nodes/nodes.transport.js';
import { applyInboundsForNode } from './inbounds.queue.js';

/**
 * A-275, stand 26.10 on aeza-de-01: mieru refused its first push ("no user
 * found") and the whole push failed, so the roster never went out and the new
 * users of the node's xray and mtproto never arrived. ADAPTER_FAILED is the
 * agent's answer after it applied every core it could; the roster goes to
 * what applied, and the push still counts as failed.
 */
let app: FastifyInstance;
let token: string;

beforeEach(async () => {
  app = await buildApp();
  await cleanDatabase();
  token = await registerAndLogin(app);
  vi.spyOn(NodeTransport.prototype, 'listAssets').mockRejectedValue(new NodeRequestError('404', 404, null));
});

afterEach(async () => {
  vi.restoreAllMocks();
  await app.close();
});

afterAll(async () => {
  await prisma.$disconnect();
  await closeRedis();
});

const auth = () => ({ authorization: `Bearer ${token}` });
async function post(url: string, payload: unknown) {
  const res = await app.inject({ method: 'POST', url, headers: auth(), payload });
  expect(res.statusCode, res.body).toBeLessThan(300);
  return JSON.parse(res.body);
}

const VLESS = {
  security: 'reality',
  realityDest: 'www.microsoft.com:443',
  realityServerNames: ['www.microsoft.com'],
  realityPrivateKey: 'k'.repeat(43),
  realityPublicKey: 'p'.repeat(43),
  realityShortIds: ['0123abcd'],
  network: 'raw',
};

async function nodeWithUser(): Promise<{ nodeId: string; userId: string }> {
  const n = await post('/api/nodes', { name: 'de-01', address: 'de-01.test', protocol: 'xray' });
  const p = await post('/api/profiles', { name: 'vless-de', protocol: 'xray', config: VLESS });
  await post('/api/hosts', { profileId: p.id, nodeId: n.id, port: 443, remark: 'Default' });
  const sq = await post('/api/squads', { name: 'de', profileIds: [p.id] });
  const u = await post('/api/users', { username: 'new_user', groupIds: [sq.id] });
  return { nodeId: n.id as string, userId: u.id as string };
}

function roster(): AddUserRequest[] {
  const sent: AddUserRequest[] = [];
  vi.spyOn(NodeTransport.prototype, 'addUsers').mockImplementation(async (batch) => {
    sent.push(...batch.users);
    return { results: batch.users.map((u) => ({ userId: u.userId, ok: true })) };
  });
  vi.spyOn(NodeTransport.prototype, 'addUser').mockImplementation(async (req) => {
    sent.push(req);
  });
  return sent;
}

const MIERU_REFUSAL =
  '1/2 inbounds failed to apply: mieru-de (mieru): mita start: exit status 1 ' +
  '(start mita server proxy failed: rpc error: code = Unknown desc = no user found)';

describe('a push one core refused (ADAPTER_FAILED)', () => {
  it('still hands the roster to the cores that applied, and the push stays failed', async () => {
    const { nodeId, userId } = await nodeWithUser();
    vi.spyOn(NodeTransport.prototype, 'applyInbounds').mockRejectedValue(
      new NodeRequestError(`Node de-01.test returned 500: ${MIERU_REFUSAL}`, 500, {
        error: 'ADAPTER_FAILED',
        message: MIERU_REFUSAL,
      }),
    );
    const sent = roster();

    // Still fails: the error stays on the node and BullMQ retries the push.
    await expect(applyInboundsForNode(nodeId, 1n)).rejects.toThrow(/no user found/);
    expect(sent.map((u) => u.userId)).toContain(userId);

    const n = await prisma.node.findUniqueOrThrow({ where: { id: nodeId } });
    expect((n.lastInboundSyncError as { message: string }).message).toContain('mieru-de (mieru)');
    expect(n.lastInboundSyncAt).toBeNull();
    expect(n.appliedRevision).toBe(0n);
  });

  it('a push that never reached the agent sends no roster', async () => {
    const { nodeId } = await nodeWithUser();
    vi.spyOn(NodeTransport.prototype, 'applyInbounds').mockRejectedValue(new Error('connect ECONNREFUSED'));
    const sent = roster();
    await expect(applyInboundsForNode(nodeId)).rejects.toThrow(/ECONNREFUSED/);
    expect(sent).toEqual([]);
  });

  it('a refusal before applying (another 4xx/5xx code) sends no roster', async () => {
    const { nodeId } = await nodeWithUser();
    vi.spyOn(NodeTransport.prototype, 'applyInbounds').mockRejectedValue(
      new NodeRequestError('Node de-01.test returned 409: GEO_MISSING', 409, { error: 'GEO_MISSING', message: 'x' }),
    );
    const sent = roster();
    await expect(applyInboundsForNode(nodeId)).rejects.toThrow();
    expect(sent).toEqual([]);
  });
});

const PENDING = {
  error: 'AWG_RETIREMENT_PENDING',
  message: 'WireGuard interface retirement is not confirmed',
};
const RECEIPT = 'oPaQue-RosterReceipt';

async function withAgent(
  handle: (path: string, body: unknown) => { status: number; body: unknown },
  run: (address: string) => Promise<void>,
) {
  vi.mocked(NodeTransport.prototype.listAssets).mockRestore();
  const ca = await bootstrapCa();
  const cert = await generateNodeCert(ca, {
    commonName: 'localhost',
    sans: [{ type: 'ip', value: '127.0.0.1' }],
  });
  const server = createServer({
    cert: cert.certPem,
    key: cert.privateKeyPem,
    ca: ca.certPem,
    requestCert: true,
    rejectUnauthorized: true,
  }, (req, res) => {
    const chunks: Buffer[] = [];
    req.on('data', (chunk: Buffer) => chunks.push(chunk));
    req.on('end', () => {
      const raw = Buffer.concat(chunks).toString('utf8');
      const answer = handle(req.url ?? '', raw ? JSON.parse(raw) : undefined);
      res.writeHead(answer.status, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify(answer.body));
    });
  });
  await new Promise<void>((resolve, reject) => {
    server.once('error', reject);
    server.listen(0, '127.0.0.1', resolve);
  });
  try {
    await run('127.0.0.1:' + (server.address() as AddressInfo).port);
  } finally {
    await closeNodeTransport();
    await new Promise<void>((resolve, reject) => server.close((err) => err ? reject(err) : resolve()));
  }
}

async function retirementFixture(address: string) {
  const node = await post('/api/nodes', { name: 'retirement', address, protocol: 'xray' });
  async function bind(name: string, protocol: string, config: object, port: number) {
    const profile = await post('/api/profiles', { name, protocol, config });
    const binding = await post('/api/bindings', { profileId: profile.id, nodeId: node.id, port });
    await post('/api/hosts', { bindingId: binding.id, remark: name });
    return { profileId: profile.id as string, bindingId: binding.id as string };
  }
  const one = await bind('confirmed-one', 'xray', VLESS, 443);
  const two = await bind('confirmed-two', 'xray', VLESS, 4443);
  const other = await bind('unconfirmed-other', 'shadowsocks', { method: 'aes-256-gcm' }, 8388);
  const awg = await bind('pending-awg', 'amneziawg', {
    subnet: '10.66.66.0/24',
    serverPrivateKey: 'a'.repeat(44),
    serverPublicKey: 'b'.repeat(44),
    obfuscation: {},
  }, 51820);

  async function member(username: string, profileIds: string[]) {
    const squad = await post('/api/squads', { name: username, profileIds });
    return (await post('/api/users', { username, groupIds: [squad.id] })).id as string;
  }
  const mixedUser = await member('mixed_user', [one.profileId, other.profileId, awg.profileId]);
  const otherUser = await member('other_user', [other.profileId]);
  return { nodeId: node.id as string, one: one.bindingId, two: two.bindingId,
    other: other.bindingId, awg: awg.bindingId, mixedUser, otherUser };
}

describe('AWG retirement pending over the agent HTTP routes', () => {
  it('updates only the confirmed adapter scope and records success on the full retry', async () => {
    let fixture: Awaited<ReturnType<typeof retirementFixture>>;
    let retired = false;
    const draws: ApplyInboundsRequest[] = [];
    const confirmed: (AddUsersRequest & ConfirmedRosterScope)[] = [];
    const ordinary: AddUsersRequest[] = [];
    const single: unknown[] = [];

    await withAgent((path, body) => {
      switch (path) {
        case '/applyInbounds':
          draws.push(body as ApplyInboundsRequest);
          return retired
            ? { status: 200, body: { applied: 4, skipped: 0 } }
            : { status: 503, body: {
              ...PENDING, confirmedInboundIds: [fixture.two, fixture.one], rosterReceipt: RECEIPT,
            } };
        case '/v2/addConfirmedUsers':
        case '/addUsers': {
          const batch = body as AddUsersRequest & ConfirmedRosterScope;
          if (path === '/v2/addConfirmedUsers') confirmed.push(batch);
          else ordinary.push(batch);
          return { status: 200, body: { results: batch.users.map(({ userId }) => ({ userId, ok: true })) } };
        }
        case '/addUser':
          single.push(body);
          return { status: 200, body: { ok: true } };
        default:
          return { status: 404, body: { error: 'NOT_FOUND' } };
      }
    }, async (address) => {
      fixture = await retirementFixture(address);
      const { nodeId, one, two, other, awg, mixedUser, otherUser } = fixture;
      const previous = new Date('2026-01-01T00:00:00.000Z');
      const hashKey = 'node:' + nodeId + ':pushedSha';
      await prisma.node.update({
        where: { id: nodeId },
        data: { appliedRevision: 2n, lastInboundSyncAt: previous, chainSentAt: previous },
      });
      await redis.set(hashKey, 'previous-drawing');

      await expect(applyInboundsForNode(nodeId, 3n)).rejects.toMatchObject({
        status: 503, body: expect.objectContaining(PENDING),
      });
      expect(draws[0]?.inbounds.map(({ id }) => id).sort()).toEqual([one, two, other, awg].sort());
      expect(ordinary).toHaveLength(0);
      expect(single).toHaveLength(0);
      expect(confirmed).toHaveLength(1);
      expect(confirmed[0]).toMatchObject({ onlyInboundIds: [two, one], rosterReceipt: RECEIPT });
      const users = confirmed[0]!.users;
      expect(new Map(users.map(({ userId, inboundIds }) => [userId, inboundIds]))).toEqual(
        new Map([[mixedUser, [one]], [otherUser, []]]),
      );
      for (const { credentials } of users) {
        expect(credentials).not.toHaveProperty('amneziawgPublicKey');
        expect(credentials).not.toHaveProperty('amneziawgAllowedIp');
        expect(credentials).not.toHaveProperty('amneziawgAllowedIp3');
      }
      expect(await prisma.node.findUniqueOrThrow({ where: { id: nodeId } })).toMatchObject({
        appliedRevision: 2n,
        lastInboundSyncAt: previous,
        chainSentAt: previous,
        lastInboundSyncError: { message: expect.stringContaining(PENDING.message) },
      });
      expect(await redis.get(hashKey)).toBe('previous-drawing');
      expect(await prisma.amneziawgPeer.count()).toBe(0);

      retired = true;
      await applyInboundsForNode(nodeId, 3n);
      expect(draws).toHaveLength(2);
      expect(ordinary).toHaveLength(1);
      expect(confirmed).toHaveLength(1);
      expect(ordinary[0]!.users.find(({ userId }) => userId === mixedUser)?.inboundIds?.sort())
        .toEqual([one, other, awg].sort());
      expect(await prisma.node.findUniqueOrThrow({ where: { id: nodeId } })).toMatchObject({
        appliedRevision: 3n, lastInboundSyncError: null,
      });
      expect(await redis.get(hashKey)).toMatch(/^[a-f0-9]{64}$/);
    });
  });

  it('skips unproved 503 and avoids legacy delivery on stale or unsupported receipts', async () => {
    let reply: object = PENDING;
    let scopedStatus = 409;
    let assetsFail = false;
    const mutations: string[] = [];
    await withAgent((path) => {
      if (path === '/assets') return assetsFail
        ? { status: 503, body: reply }
        : { status: 404, body: { error: 'NOT_FOUND' } };
      if (path === '/applyInbounds') return { status: 503, body: reply };
      mutations.push(path);
      return { status: scopedStatus, body: { error: 'REFUSED', message: 'scoped delivery refused' } };
    }, async (address) => {
      const { nodeId, one, awg } = await retirementFixture(address);
      const proof = { confirmedInboundIds: [one], rosterReceipt: RECEIPT };
      for (const invalid of [
        { ...proof, error: 'UNKNOWN_FAILURE' },
        PENDING,
        { ...PENDING, ...proof, confirmedInboundIds: [] },
        { ...PENDING, ...proof, rosterReceipt: '' },
        { ...PENDING, ...proof, confirmedInboundIds: [one, one] },
        { ...PENDING, ...proof, confirmedInboundIds: [one, awg] },
        { ...PENDING, ...proof, confirmedInboundIds: [one, 'unknown'] },
      ]) {
        reply = invalid;
        await expect(applyInboundsForNode(nodeId)).rejects.toMatchObject({ status: 503 });
      }
      expect(mutations).toEqual([]);

      reply = { ...PENDING, ...proof };
      assetsFail = true;
      await expect(applyInboundsForNode(nodeId)).rejects.toMatchObject({ status: 503 });
      expect(mutations).toEqual([]);
      assetsFail = false;
      for (scopedStatus of [409, 404]) {
        await expect(applyInboundsForNode(nodeId)).rejects.toMatchObject({
          status: 503, body: expect.objectContaining(PENDING),
        });
      }
      expect(mutations).toEqual(['/v2/addConfirmedUsers', '/v2/addConfirmedUsers']);
    });
  });
});
