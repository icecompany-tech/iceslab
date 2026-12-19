import { payloadRecipes } from '../core-releases/install-recipes.js';
import type { FastifyInstance, FastifyReply, FastifyRequest } from 'fastify';
import { z } from 'zod';
import { DnsEditorBody } from './nodes.dns-schema.js';
import { TRANSPORTS } from '@iceslab/shared';
import { requireAuth } from '../auth/auth.hook.js';
import { config } from '../../config.js';
import {
  CreateNodeSchema,
  UpdateNodeSchema,
  ListNodesQuerySchema,
  NodeIdParamSchema,
} from './nodes.schemas.js';
import * as nodesService from './nodes.service.js';
import { checkNodePortExposure } from './nodes.exposure.js';
import { getNodeSyncStatus } from './nodes.sync-status.js';
import { portClaimsOnNode } from './node-ports.js';
import { readChainSecret } from './chain-secret.js';
import {
  PolicyDoesNotFitNodeError,
  agentPolicyReportForNode,
  explainPolicyForNode,
} from '../node-policies/node-policies.service.js';
import { cascadeXrayDrawingForNode } from '../inbounds/inbounds.queue.js';
import { prisma } from '../../prisma.js';
import { bootstrapUsable } from './node-payload.js';
import { mapNodeToPublic } from './nodes.mapper.js';
import * as bootstrap from './bootstrap.service.js';
import { NodeCertRotationError, rotateNodeCert } from './node-cert-rotation.js';
import { NodeConnLogError, clearNodeConnLog, readNodeConnLog } from './node-conn-log.js';
import { nodeLingering } from '../stats/lingering.js';
import { audit } from '../audit/audit.hook.js';
import { nodeTarget, policyTarget } from '../audit/audit.targets.js';

/**
 * Derive the panel URL the admin is currently using to talk to the API.
 * Prefers PUBLIC_URL env var (set in docker-compose) over request-derived
 * heuristics, the heuristic breaks when Caddy doesn't forward X-Forwarded-Proto.
 */
function publicUrlFromRequest(request: FastifyRequest): string {
  if (config.PUBLIC_URL) return config.PUBLIC_URL.replace(/\/$/, '');
  const xfHost = request.headers['x-forwarded-host']?.toString();
  const proto =
    request.headers['x-forwarded-proto']?.toString() ||
    (xfHost ? 'https' : (request as unknown as { protocol?: string }).protocol) ||
    'http';
  const host = xfHost || request.headers.host || 'localhost:3000';
  return `${proto}://${host}`;
}

const BootstrapTokenParam = z.object({ token: z.string().regex(/^bs_[A-Za-z0-9_-]+$/).max(64) });
const BootstrapFileBody = z.object({ token: z.string().regex(bootstrap.BootstrapFileTokenPattern) });
const auth = { onRequest: [requireAuth] };


export async function nodesRoutes(app: FastifyInstance): Promise<void> {
  await app.register((await import('../observations/observations.routes.js')).observationRoutes);
  // Public bootstrap-redeem route: the token IS the credential (single-use,
  // 15-min TTL). Per-route auth opt-in pattern matches auth.routes.ts and
  // avoids the addHook scope ambiguity that previously made this 401.
  app.get('/api/internal/bootstrap/:token', {
    config: {
      // Token is a one-shot 192-bit secret, but we still don't want to be
      // a guessing oracle. 10 attempts/min/IP is enough for the legitimate
      // single redeem and slow enough that brute-forcing within the 15-min
      // TTL is infeasible.
      rateLimit: {
        max: config.RATE_LIMIT_BOOTSTRAP_PER_MIN,
        timeWindow: '1 minute',
      },
    },
  }, async (request, reply) => {
    const params = BootstrapTokenParam.parse(request.params);
    try {
      const payload = await bootstrap.redeemBootstrapToken(params.token);
      return reply.type('text/plain').send(payload);
    } catch (err) {
      if (err instanceof bootstrap.BootstrapTokenError) {
        return reply.code(err.httpStatus).send({
          error: err.reason,
          message: err.message,
        });
      }
      throw err;
    }
  });

  // Slice 38: heartbeat self-destruct. Public-but-Bearer-authed; the
  // bearer is an HMAC the agent received in its bootstrap payload.
  await app.register(
    async (s) => {
      const { heartbeatRoutes } = await import('./heartbeat.routes.js');
      await heartbeatRoutes(s);
    },
    { prefix: '/api/internal/nodes' },
  );

  app.post('/api/nodes', auth, async (request, reply) => {
    const input = CreateNodeSchema.parse(request.body);
    if (input.coreRecipes && (request.apiToken || request.admin?.role !== 'admin')) return reply.code(403).send({ error: 'ADMIN_SESSION_REQUIRED' });
    try {
      const node = await nodesService.createNode(input, {
        panelUrl: publicUrlFromRequest(request),
      });
      return reply.code(201).send(node);
    } catch (err) {
      if (err instanceof nodesService.NodeAlreadyExistsError) {
        return reply.code(409).send({ error: 'CONFLICT', message: err.message });
      }
      // intendedEngines, protocol and singboxEngine that contradict each other.
      if (err instanceof nodesService.NodeEnginesError) {
        return reply.code(400).send({ error: err.code, message: err.message, path: [err.path] });
      }
      if (err instanceof nodesService.CoreVersionIntentError) {
        return reply
          .code(400)
          .send({ error: err.code, message: err.message, problems: err.problems });
      }
      throw err;
    }
  });

  // E30a: a new self-signed certificate for the node's native hysteria, pushed
  // at once. Only for a node addressed by IP; with an FQDN hysteria takes ACME.
  app.post('/api/nodes/:id/hysteria-tls/rotate', auth, async (request, reply) => {
    const params = NodeIdParamSchema.parse(request.params);
    try {
      return reply.send({ hysteriaTls: await nodesService.rotateNodeHysteriaTls(params.id) });
    } catch (err) {
      if (err instanceof nodesService.NodeNotFoundError) {
        return reply.code(404).send({ error: 'NOT_FOUND', message: err.message });
      }
      if (err instanceof nodesService.HysteriaTlsNotSelfSignedError) {
        return reply.code(409).send({ error: err.code, message: err.message, nodeName: err.nodeName });
      }
      throw err;
    }
  });

  // A-124: renew the node's mTLS server certificate now, the cron's work done
  // on request. 200 { fingerprint, notAfter }. 404 unknown node; 409
  // UPDATE_AGENT (the agent has no rotation), PENDING (an earlier one waits
  // for its confirm); 502 for a node that refused the pair, did not confirm,
  // or did not answer: the node keeps or goes back to its old pair.
  app.post('/api/nodes/:id/cert/rotate', auth, async (request, reply) => {
    const params = NodeIdParamSchema.parse(request.params);
    const target = await nodeTarget(params.id);
    const entry = target ? audit(request, { action: 'node.cert.rotate', target }) : null;
    try {
      const rotated = await rotateNodeCert(params.id);
      if (entry) entry.detail = { notAfter: new Date(rotated.notAfter).toISOString() };
      return reply.send(rotated);
    } catch (err) {
      if (err instanceof NodeCertRotationError) {
        const status = err.code === 'NODE_NOT_FOUND' ? 404 : err.code === 'UPDATE_AGENT' || err.code === 'PENDING' ? 409 : 502;
        return reply.code(status).send({ error: `CERT_${err.code}`, message: err.message });
      }
      throw err;
    }
  });

  // A-265: the connection lines an older agent left in the node's journal and
  // syslog. GET 200 ConnLogTraceResponse, POST .../clear 200
  // ConnLogClearResponse (a step that failed is in its results, not a code).
  // 404 unknown node; 409 UPDATE_AGENT, the agent has no /connLog; 502
  // CONN_LOG_NODE_FAILED when the node did not answer or refused.
  const connLogRefusal = (err: unknown, reply: FastifyReply) => {
    if (!(err instanceof NodeConnLogError)) throw err;
    if (err.code === 'NODE_NOT_FOUND') return reply.code(404).send({ error: 'NOT_FOUND', message: err.message });
    if (err.code === 'UPDATE_AGENT') return reply.code(409).send({ error: 'UPDATE_AGENT', message: err.message });
    return reply.code(502).send({ error: 'CONN_LOG_NODE_FAILED', message: err.message });
  };
  app.get('/api/nodes/:id/conn-log', auth, async (request, reply) => {
    const params = NodeIdParamSchema.parse(request.params);
    try {
      return reply.send(await readNodeConnLog(params.id));
    } catch (err) {
      return connLogRefusal(err, reply);
    }
  });
  app.post('/api/nodes/:id/conn-log/clear', auth, async (request, reply) => {
    const params = NodeIdParamSchema.parse(request.params);
    const target = await nodeTarget(params.id);
    const entry = target ? audit(request, { action: 'node.connLog.clear', target }) : null;
    try {
      const cleared = await clearNodeConnLog(params.id, request.admin?.id ?? null);
      if (entry) entry.detail = { outcome: cleared.results.map((r) => ({ source: r.source, state: r.state })) };
      return reply.send(cleared);
    } catch (err) {
      return connLogRefusal(err, reply);
    }
  });

  app.post('/api/nodes/:id/bootstrap', auth, async (request, reply) => {
    reply.header('Cache-Control', 'no-store');
    const { id } = NodeIdParamSchema.parse(request.params);
    const raw = await prisma.node.findFirst({ where: { id, deletedAt: null } });
    if (!raw) return reply.code(404).send({ error: 'NOT_FOUND' });

    const panelUrl = publicUrlFromRequest(request);
    const payloadOnly = !bootstrapUsable(panelUrl);
    const tokenInfo = !payloadOnly
      ? await bootstrap.issueBootstrapToken(id)
      : await bootstrap.issueBootstrapFileToken(raw);
    const node = mapNodeToPublic(raw);
    return reply.code(201).send({
      token: tokenInfo.token,
      expiresAt: tokenInfo.expiresAt.toISOString(),
      ...(payloadOnly && !request.apiToken ? { payloadDownloadAvailable: true } : {}),
      ...(await nodesService.installOf(panelUrl, tokenInfo.token, node.address, node.hardening, node.intendedEngines, Boolean(payloadRecipes(raw.coreRecipes)['tproxy-server']))),
    });
  });

  app.post('/api/nodes/:id/bootstrap/payload', auth, async (request, reply) => {
    reply.header('Cache-Control', 'no-store');
    if (request.apiToken) {
      return reply.code(403).send({ error: 'FORBIDDEN', message: 'Sign in to the panel to download an installation file.' });
    }
    const { id } = NodeIdParamSchema.parse(request.params);
    const { token } = BootstrapFileBody.parse(request.body);
    try {
      const payload = await bootstrap.redeemBootstrapFileToken(id, token);
      return reply
        .header('Content-Disposition', 'attachment; filename="iceslab-node.payload"')
        .type('text/plain')
        .send(payload);
    } catch (err) {
      if (err instanceof bootstrap.BootstrapTokenError) {
        return reply.code(err.httpStatus).send({ error: err.reason, message: err.message });
      }
      throw err;
    }
  });

  /**
   * The chain process's socks password, for acceptance on a stand.
   *
   * ⚠ THE ONLY WAY THIS SECRET LEAVES THE PANEL other than the chain block
   * itself, and the reason it exists at all is that the field test has to check
   * that the password the node's core presents is the one its chain expects.
   * The alternative is reading a config file over ssh, which is exactly the
   * manual step this panel is meant to remove.
   *
   * Behind the same admin auth as the bootstrap token, which is the access
   * class it belongs to: both hand over something that lets a holder talk to a
   * node as if they were us. It never mints, so asking about a node with no
   * chain answers `null` rather than quietly creating a credential.
   */
  app.get('/api/nodes/:id/chain-secret', auth, async (request, reply) => {
    const params = NodeIdParamSchema.parse(request.params);
    try {
      await nodesService.getNodeById(params.id);
      return reply.send({ secret: await readChainSecret(params.id) });
    } catch (err) {
      if (err instanceof nodesService.NodeNotFoundError) {
        return reply.code(404).send({ error: 'NOT_FOUND', message: err.message });
      }
      throw err;
    }
  });

  /**
   * Is this port free on this node, and how sure are we?
   *
   * Its own endpoint rather than a warning on the 201, because the panel asks
   * when the operator leaves the port field, and a 201 arrives after the save
   * they were trying to get right.
   *
   * The answer never says "free" without saying how completely it looked.
   * Three sources claim a node's ports: bindings and cascade legs, which are
   * ours, and the services a core opens for itself, which only the node knows.
   * A node that has never reported, or one whose agent predates that field,
   * leaves the third source silent, and `certainty: 'partial'` is how the
   * screen says "nothing known against it" instead of "free".
   *
   * `ok` answers the question asked, so it is false only when something is
   * actually in the way. A partial answer with no conflicts is `ok: true,
   * certainty: 'partial'`: refusing on ignorance would block the port a node
   * has legitimately had free since before the agent could say so.
   */
  app.post('/api/nodes/:id/port-check', auth, async (request, reply) => {
    const params = NodeIdParamSchema.parse(request.params);
    const body = z
      .object({
        port: z.number().int().min(1).max(65535),
        // Required, not defaulted: 443/TCP and 443/UDP are different sockets,
        // and a default here would answer a question nobody asked.
        transport: z.enum(TRANSPORTS),
        // The binding being edited, so an unchanged save does not report the
        // row colliding with itself.
        exceptBindingId: z.string().uuid().optional(),
      })
      .parse(request.body);
    try {
      // 404 before the check: "no conflicts on a node that does not exist" is
      // a true sentence and a useless one.
      await nodesService.getNodeById(params.id);
    } catch (err) {
      if (err instanceof nodesService.NodeNotFoundError) {
        return reply.code(404).send({ error: 'NOT_FOUND', message: err.message });
      }
      throw err;
    }
    const { owners, certainty } = await portClaimsOnNode(params.id, [body.port], {
      exceptBindingId: body.exceptBindingId,
    });
    const conflicts = owners.filter((o) => o.transport === body.transport);
    // Who holds the SAME number on the OTHER transport, when anybody does.
    //
    // The port is free and the screen should say more than "free": 443/UDP
    // beside a REALITY on 443/TCP is the pair the panel used to refuse, and an
    // operator who has just been told that is a collision deserves to be told,
    // by name, that it is not. The panel cannot work it out on its own, because
    // "who listens on the other socket" was never in any answer it gets.
    //
    // null when the number is free on both, so the screen has one thing to test
    // rather than an empty object to interpret.
    const other = owners.find((o) => o.transport !== body.transport);
    return reply.send({
      ok: conflicts.length === 0,
      certainty,
      conflicts,
      otherTransport: other ? { holder: other } : null,
      // A KEY, like ownerKey, for the same reason: the screen is bilingual and
      // writes the sentence itself. null when there is nothing to explain.
      note:
        certainty === 'full'
          ? null
          : 'reserved-ports-unknown',
    });
  });

  // WARP egress (feat/warp-native): register a free Cloudflare WARP device for
  // this node and enable per-node egress. The Cloudflare call lives in the warp
  // service; this is the live path of the registration spike.
  app.post('/api/nodes/:id/warp/register', auth, async (request, reply) => {
    const params = NodeIdParamSchema.parse(request.params);
    try {
      return reply.send(await nodesService.registerNodeWarp(params.id));
    } catch (err) {
      if (err instanceof nodesService.NodeNotFoundError) {
        return reply.code(404).send({ error: 'NOT_FOUND', message: err.message });
      }
      throw err;
    }
  });

  // Turn off WARP egress (keeps the registered creds for instant re-enable).
  app.delete('/api/nodes/:id/warp', auth, async (request, reply) => {
    const params = NodeIdParamSchema.parse(request.params);
    try {
      return reply.send(await nodesService.disableNodeWarp(params.id));
    } catch (err) {
      if (err instanceof nodesService.NodeNotFoundError) {
        return reply.code(404).send({ error: 'NOT_FOUND', message: err.message });
      }
      throw err;
    }
  });

  app.get('/api/nodes', auth, async (request, reply) => {
    const query = ListNodesQuerySchema.parse(request.query);
    return reply.send(await nodesService.listNodes(query));
  });

  app.get('/api/nodes/:id', auth, async (request, reply) => {
    const params = NodeIdParamSchema.parse(request.params);
    try {
      const node = await nodesService.getNodeById(params.id);
      // A-218: users taken off this node whose xray connections are still
      // open; null when not checked (stats/lingering.ts).
      return reply.send({ ...node, lingering: await nodeLingering(params.id) });
    } catch (err) {
      if (err instanceof nodesService.NodeNotFoundError) {
        return reply.code(404).send({ error: 'NOT_FOUND', message: err.message });
      }
      throw err;
    }
  });

  // A-232: which rules of the node's policy the push leaves out here, and why.
  // 200 { policyId, drawing, notDrawn: [{ ruleId, reason }], agent: { drawing,
  // notDrawn: [{ exit, direction, ruleIds }], renderedAt, observedAt } | null };
  // notDrawn empty
  // when every rule goes out, policyId null when the node has none. By the
  // drawing the panel SENDS; an agent whose chain was refused may draw another
  // and rename or drop a cascade rule there (its journal says so).
  app.get('/api/nodes/:id/policy-drawing', auth, async (request, reply) => {
    const params = NodeIdParamSchema.parse(request.params);
    const node = await prisma.node.findFirst({ where: { id: params.id, deletedAt: null }, select: { policyId: true } });
    if (!node) return reply.code(404).send({ error: 'NOT_FOUND' });
    const drawing = await cascadeXrayDrawingForNode(params.id);
    // A-277: `ungated` = rule ids into a cascade drawn for every user, because
    // this entry cannot tell its users apart (hysteria, AmneziaWG).
    const { notDrawn, ungated } = await explainPolicyForNode(params.id, drawing);
    // Beside it, what the node's xray says it did with the last render it
    // accepted; null from an agent that does not report it.
    const agent = await agentPolicyReportForNode(params.id);
    return reply.send({ policyId: node.policyId, drawing, notDrawn, ungated, agent });
  });

  // Did the last save reach this machine? The node card draws "saved, not
  // applied yet" from this; see nodes.sync-status for why the answer needs the
  // bindings, profiles, hosts and cascades behind the node and not just its row.
  app.get('/api/nodes/:id/sync-status', auth, async (request, reply) => {
    const params = NodeIdParamSchema.parse(request.params);
    const status = await getNodeSyncStatus(params.id);
    if (!status) return reply.code(404).send({ error: 'NOT_FOUND' });
    return reply.send(status);
  });

  // G4 probe-exposure: compare the node's open ufw ports to the expected set.
  // Advisory + best-effort (an old/unreachable agent or ufw-less host returns
  // checked:false), so it never throws a 4xx/5xx for a reachable request.
  app.get('/api/nodes/:id/exposure', auth, async (request, reply) => {
    const params = NodeIdParamSchema.parse(request.params);
    return reply.send(await checkNodePortExposure(params.id));
  });

  app.put('/api/nodes/:id/dns', auth, async (request, reply) => {
    const { id } = NodeIdParamSchema.parse(request.params);
    const input = DnsEditorBody.parse(request.body);
    try {
      return reply.send(await nodesService.updateNode(id, input));
    } catch (err) {
      if (err instanceof nodesService.NodeNotFoundError) return reply.code(404).send({ error: 'NOT_FOUND' });
      throw err;
    }
  });

  app.put('/api/nodes/:id', auth, async (request, reply) => {
    const params = NodeIdParamSchema.parse(request.params);
    const input = UpdateNodeSchema.parse(request.body);
    if (input.coreRecipes && (request.apiToken || request.admin?.role !== 'admin')) return reply.code(403).send({ error: 'ADMIN_SESSION_REQUIRED' });
    // Э3 policy on a node: a change of policyId is a detach of the old one
    // and an attach of the new one, a row each; the rest of a node save is
    // not in wave 1.
    if (input.policyId !== undefined) {
      const node = await prisma.node.findUnique({
        where: { id: params.id },
        select: { name: true, policyId: true, policy: { select: { name: true } } },
      });
      if (node && node.policyId !== input.policyId) {
        const target = { kind: 'node', id: params.id, label: node.name } as const;
        if (node.policyId && node.policy) {
          audit(request, { action: 'nodePolicy.detach', target, detail: { policyId: node.policyId, policyLabel: node.policy.name } });
        }
        const next = input.policyId ? await policyTarget(input.policyId) : null;
        if (input.policyId && next) {
          audit(request, { action: 'nodePolicy.attach', target, detail: { policyId: input.policyId, policyLabel: next.label } });
        }
      }
    }
    try {
      return reply.send(await nodesService.updateNode(params.id, input));
    } catch (err) {
      if (err instanceof nodesService.NodeNotFoundError) {
        return reply.code(404).send({ error: 'NOT_FOUND', message: err.message });
      }
      if (err instanceof nodesService.NodeAlreadyExistsError) {
        return reply.code(409).send({ error: 'CONFLICT', message: err.message });
      }
      // Э3: the policy the operator just chose cannot be carried out here (a
      // WARP rule with no WARP on this node, a cascade direction it does not
      // dial). 409, and the message names the node and the reason: the core
      // would refuse it too, but minutes later and in a worker log.
      if (err instanceof PolicyDoesNotFitNodeError) {
        return reply
          .code(409)
          .send({ error: 'POLICY_DOES_NOT_FIT_NODE', message: err.message });
      }
      // A version the manifest does not list: no checksum to install it by.
      // `problems` names each component and what it can be instead.
      if (err instanceof nodesService.CoreVersionIntentError) {
        return reply
          .code(400)
          .send({ error: err.code, message: err.message, problems: err.problems });
      }
      throw err;
    }
  });

  app.delete('/api/nodes/:id', auth, async (request, reply) => {
    const params = NodeIdParamSchema.parse(request.params);
    try {
      await nodesService.deleteNode(params.id);
      return reply.code(204).send();
    } catch (err) {
      if (err instanceof nodesService.NodeNotFoundError) {
        return reply.code(404).send({ error: 'NOT_FOUND', message: err.message });
      }
      // The node is a hop or a way out of a cascade that is switched on.
      // Named separately from CONFLICT so the screen can link straight to the
      // cascades instead of leaving the operator to find them.
      if (err instanceof nodesService.NodeInUseByCascadeError) {
        return reply.code(409).send({
          error: err.code,
          message: err.message,
          cascades: err.cascades,
        });
      }
      throw err;
    }
  });
}
