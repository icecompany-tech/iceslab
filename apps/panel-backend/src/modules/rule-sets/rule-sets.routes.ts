import type { FastifyInstance, FastifyReply } from 'fastify';
import { z } from 'zod';
import { requireAuth } from '../auth/auth.hook.js';
import { RuleSetError, RuleSetInput } from './rule-sets.entries.js';
import { createRuleSet, listRuleSets, getRuleSet, updateRuleSet, refreshRuleSet, deleteRuleSet } from './rule-sets.service.js';

const params = z.object({ id: z.uuid() });
const auth = { onRequest: [requireAuth] };

async function handle(reply: FastifyReply, status: number, fn: () => Promise<unknown>) {
  try { return reply.code(status).send(await fn()); }
  catch (err) {
    if (err instanceof RuleSetError) return reply.code(err.status).send({ error: err.code, message: err.message, ...err.detail });
    if (err instanceof z.ZodError) {
      const issue = err.issues[0];
      return reply.code(400).send({ error: 'RULE_SET_INVALID', message: issue?.message, field: issue?.path[0],
        ...(issue?.path[0] === 'entries' && typeof issue.path[1] === 'number' ? { line: issue.path[1] + 1 } : {}) });
    }
    throw err;
  }
}

export async function ruleSetsRoutes(app: FastifyInstance) {
  app.get('/api/rule-sets', auth, async () => ({ ruleSets: await listRuleSets() }));
  app.get('/api/rule-sets/:id', auth, (req, reply) => handle(reply, 200, () => getRuleSet(params.parse(req.params).id)));
  app.post('/api/rule-sets', auth, (req, reply) => handle(reply, 201, () => createRuleSet(RuleSetInput.parse(req.body))));
  app.put('/api/rule-sets/:id', auth, (req, reply) => handle(reply, 200, () => updateRuleSet(params.parse(req.params).id, RuleSetInput.parse(req.body))));
  app.post('/api/rule-sets/:id/refresh', auth, (req, reply) => handle(reply, 200, () => refreshRuleSet(params.parse(req.params).id)));
  app.delete('/api/rule-sets/:id', auth, (req, reply) => handle(reply, 204, () => deleteRuleSet(params.parse(req.params).id)));
}
