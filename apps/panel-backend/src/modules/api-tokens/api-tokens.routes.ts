import type { FastifyInstance, FastifyReply, FastifyRequest } from 'fastify';
import { z } from 'zod';
import { requireAuth } from '../auth/auth.hook.js';
import { PermissiveUuid } from '../../lib/util/uuid-schema.js';
import * as svc from './api-tokens.service.js';
import { monitoringOperations, selectableOperations } from '../auth/operations.js';
import { isKnownScope, requiredScopeFor } from '../auth/scope.hook.js';
import { prisma } from '../../prisma.js';
import { audit } from '../audit/audit.hook.js';

const name = z.string().trim().min(1).max(64);
const scopes = z.array(z.string().max(64)).min(1).max(32)
  .refine((values) => values.every(isKnownScope), 'Unknown scope');
const operations = z.array(z.string().max(128)).max(selectableOperations.size)
  .refine((values) => values.every((value) => selectableOperations.has(value)), 'Unknown operation')
  .refine((values) => new Set(values).size === values.length, 'Duplicate operation').nullable();
const CreateInput = z.object({ name, scopes: scopes.optional(), operations: operations.optional() })
  .refine((input) => input.operations === undefined || input.scopes !== undefined, 'Choose scopes for an operation selection');
const UpdateInput = z.strictObject({
  name: name.optional(), scopes: scopes.optional(), operations: operations.optional(),
  expectedRevision: z.number().int().positive(),
}).refine((input) => input.name !== undefined || input.scopes !== undefined || input.operations !== undefined, 'No changes');

const IdParam = z.object({ id: PermissiveUuid });

/** A token's scopes as the audit log keeps them: none is a full token, '*'. */
const scopesOf = (scopes: string[]) => (scopes.length === 0 ? ['*'] : scopes);

/**
 * API-tokens management endpoints are admin-JWT-only, a leaked API token
 * shouldn't be able to mint or revoke other tokens (privilege escalation).
 * The session must come from a real admin login.
 *
 * Async hook signature is REQUIRED, a sync `function` without a `done`
 * callback parameter hangs the request lifecycle in Fastify v5 (Fastify
 * waits forever for the hook to signal completion).
 */
async function blockApiTokenAccess(
  request: FastifyRequest,
  reply: FastifyReply,
): Promise<void> {
  if (request.apiToken) {
    return reply.code(403).send({
      error: 'FORBIDDEN',
      message: 'API tokens cannot manage other API tokens, log in as admin',
    });
  }
}

export async function apiTokensRoutes(app: FastifyInstance): Promise<void> {
  // Wave-14 #15: per-route auth + blockApiTokenAccess (see users.routes.ts
  // header comment). Both hooks must fire on every route, order matters,
  // blockApiTokenAccess relies on requireAuth populating req.admin first.
  const auth = { onRequest: [requireAuth, blockApiTokenAccess] };
  app.addHook('onSend', async (_req, reply) => { reply.header('Cache-Control', 'no-store'); });

  app.get('/api/api-tokens/operations', auth, async (_req, reply) =>
    reply.send({
      editable: true,
      monitoring: monitoringOperations,
      operations: [...selectableOperations].map((id) => {
        const [method, path] = id.split(' ');
        return { id, scope: requiredScopeFor(method!, path)! };
      }),
    }));

  app.get('/api/api-tokens', auth, async (_req, reply) => {
    return reply.send({ tokens: await svc.listTokens() });
  });

  app.get('/api/api-tokens/:id', auth, async (req, reply) => {
    const { id } = IdParam.parse(req.params);
    const token = await svc.getToken(id);
    return token ? reply.send(token) : reply.code(404).send({ error: 'NOT_FOUND' });
  });

  app.post('/api/api-tokens', auth, async (req, reply) => {
    const input = CreateInput.parse(req.body);
    const granted = input.scopes ?? []; // Old clients omit scopes for a full token.
    // The token by its name and what it may do; never the token, its hash or
    // a prefix. No id until it exists: a refused create keeps the name.
    const entry = audit(req, {
      action: 'apiToken.create',
      target: { kind: 'api_token', id: null, label: input.name },
      detail: { scopes: scopesOf(granted) },
    });
    try {
      const { token, plaintext } = await svc.createToken(
        input.name,
        granted,
        req.admin?.id ?? null,
        input.operations,
      );
      entry.target.id = token.id;
      return reply.code(201).send({ ...token, token: plaintext });
    } catch (err) {
      if (err instanceof svc.ApiTokenNameTakenError) {
        return reply.code(409).send({ error: 'CONFLICT', message: err.message });
      }
      throw err;
    }
  });

  app.put('/api/api-tokens/:id', auth, async (req, reply) => {
    const { id } = IdParam.parse(req.params);
    const input = UpdateInput.parse(req.body);
    const changed = (['name', 'scopes', 'operations'] as const).filter((field) => input[field] !== undefined);
    const entry = audit(req, {
      action: 'apiToken.update', target: { kind: 'api_token', id, label: input.name ?? id }, detail: { changed },
    });
    try {
      const token = await svc.updateToken(id, input);
      entry.target.label = token.name;
      return reply.send(token);
    } catch (err) {
      if (err instanceof svc.TokenConflictError) {
        return reply.code(409).send({ error: 'TOKEN_REVISION_CONFLICT', currentRevision: err.currentRevision });
      }
      if (err instanceof svc.ApiTokenNotFoundError) return reply.code(404).send({ error: 'NOT_FOUND' });
      if (err instanceof svc.ApiTokenNameTakenError) return reply.code(409).send({ error: 'CONFLICT', message: err.message });
      throw err;
    }
  });

  app.delete('/api/api-tokens/:id', auth, async (req, reply) => {
    const { id } = IdParam.parse(req.params);
    // As it stood: its name and scopes are gone with it.
    const standing = await prisma.apiToken.findUnique({ where: { id }, select: { name: true, scopes: true } });
    if (standing) {
      audit(req, {
        action: 'apiToken.revoke',
        target: { kind: 'api_token', id, label: standing.name },
        detail: { scopes: scopesOf(Array.isArray(standing.scopes) ? (standing.scopes as string[]) : []) },
      });
    }
    try {
      await svc.deleteToken(id);
      return reply.code(204).send();
    } catch (err) {
      if (err instanceof svc.ApiTokenNotFoundError) {
        return reply.code(404).send({ error: 'NOT_FOUND', message: err.message });
      }
      throw err;
    }
  });
}
