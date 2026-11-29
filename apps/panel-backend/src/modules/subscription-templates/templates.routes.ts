import type { FastifyInstance, FastifyReply, FastifyRequest } from 'fastify';
import { z } from 'zod';
import { TEMPLATE_TYPES } from '@iceslab/shared';
import { requireAuth } from '../auth/auth.hook.js';
import { TEMPLATE_BODY_MAX, TemplateInvalidError } from './templates.parse.js';
import { prisma } from '../../prisma.js';
import { diffTemplateRevision, listTemplateRevisions, TemplateRevisionError, type TemplateRevisionActor } from './templates.revisions.js';
import * as service from './templates.service.js';
import { dryRun, renderTemplateSample } from './templates.dryrun.js';
import { recordTemplateCheck } from './templates.checks.js';
import { importTemplate } from './templates.import.js';

/**
 * A-236 step 2: /api/subscription-templates, the API contract 4.5a
 * (docs/plan/subscription-templates.md); POST /import since step 8.
 */

const Name = z.string().trim().min(1, 'Name is required').max(64, 'Name too long');
const Body = z.string().max(TEMPLATE_BODY_MAX, 'the template is larger than 256 KiB');

const CreateSchema = z.object({ type: z.enum(TEMPLATE_TYPES), name: Name, body: Body });
// PUT: an absent key is not an edit; the type is not changed (a frame of one
// format is not a frame of another).
const RevisionNumber = z.number().int().positive().max(2_147_483_647);
const UpdateSchema = z.object({ name: Name.optional(), body: Body.optional(), expectedCurrentRevision: RevisionNumber.optional() });
const IdParam = z.object({ id: z.uuid().transform((id) => id.toLowerCase()) });
const RevisionParams = IdParam.extend({ revision: z.coerce.number().pipe(RevisionNumber) });
const RevisionListQuery = z.object({ before: z.coerce.number().pipe(RevisionNumber).optional() });
const RestoreRevisionBody = z.object({ expectedCurrentRevision: RevisionNumber });
const RestoreDefaultBody = RestoreRevisionBody.partial().optional();
const DryRunSchema = z.object({ type: z.enum(TEMPLATE_TYPES), body: Body });
const ImportSchema = z.object({ body: Body, type: z.enum(TEMPLATE_TYPES).optional() });

async function revisionActor(req: FastifyRequest): Promise<TemplateRevisionActor | undefined> {
  if (req.apiToken) return { type: 'apiToken', name: req.apiToken.name };
  if (!req.admin) return undefined;
  const admin = await prisma.adminUser.findUnique({
    where: { id: req.admin.id }, select: { username: true },
  });
  return admin ? { type: 'admin', name: admin.username } : undefined;
}

function refusal(reply: FastifyReply, err: unknown): FastifyReply | null {
  if (err instanceof TemplateRevisionError) {
    const status = err.code === 'TEMPLATE_REVISION_CONFLICT' ? 409 : 404;
    return reply.code(status).send({ error: err.code, currentRevision: err.currentRevision });
  }
  if (err instanceof TemplateInvalidError) {
    return reply.code(400).send({
      error: err.code,
      message: err.message,
      ...(err.line !== undefined ? { line: err.line } : {}),
      ...(err.column !== undefined ? { column: err.column } : {}),
    });
  }
  if (err instanceof service.TemplateNameTakenError) {
    return reply.code(409).send({ error: err.code, message: err.message, field: 'name' });
  }
  if (err instanceof service.TemplateDefaultProtectedError) {
    return reply.code(409).send({ error: err.code, message: err.message });
  }
  if (err instanceof service.TemplateNotDefaultError) {
    return reply.code(409).send({ error: err.code, message: err.message });
  }
  if (err instanceof service.TemplateNotFoundError) {
    return reply.code(404).send({ error: err.code, message: err.message });
  }
  return null;
}

export async function subscriptionTemplatesRoutes(app: FastifyInstance): Promise<void> {
  const auth = { onRequest: [requireAuth] };
  const guarded = (fn: (req: FastifyRequest, reply: FastifyReply) => Promise<unknown>) =>
    async (req: FastifyRequest, reply: FastifyReply) => {
      try {
        return await fn(req, reply);
      } catch (err) {
        const r = refusal(reply, err);
        if (r) return r;
        throw err;
      }
    };

  const history = {
    onRequest: [requireAuth, async (req: FastifyRequest, reply: FastifyReply) => {
      reply.header('Cache-Control', 'no-store');
      if (req.apiToken || !req.admin) {
        return reply.code(403).send({ error: 'TEMPLATE_HISTORY_ADMIN_ONLY' });
      }
    }],
  };

  app.get('/api/subscription-templates/:id/revisions', history, guarded(async (req, reply) => {
    const { id } = IdParam.parse(req.params);
    const { before } = RevisionListQuery.parse(req.query);
    return reply.send(await listTemplateRevisions(id, before));
  }));

  app.get('/api/subscription-templates/:id/revisions/:revision/diff', history, guarded(async (req, reply) => {
    const { id, revision } = RevisionParams.parse(req.params);
    return reply.send(await diffTemplateRevision(id, revision));
  }));

  app.post('/api/subscription-templates/:id/revisions/:revision/restore', history, guarded(async (req, reply) => {
    const { id, revision } = RevisionParams.parse(req.params);
    const { expectedCurrentRevision } = RestoreRevisionBody.parse(req.body);
    return reply.send(await service.restoreTemplateRevision(id, revision, expectedCurrentRevision, await revisionActor(req)));
  }));

  app.get('/api/subscription-templates', auth, async (_req, reply) => {
    return reply.send({ templates: await service.listTemplates() });
  });

  app.post('/api/subscription-templates', auth, guarded(async (req, reply) => {
    const input = CreateSchema.parse(req.body);
    return reply.code(201).send(await service.createTemplate(input, await revisionActor(req)));
  }));

  app.get('/api/subscription-templates/:id/preview', auth, guarded(async (req, reply) => {
    const { id } = IdParam.parse(req.params);
    const source = await service.readSampleSource(id);
    return reply.header('Cache-Control', 'no-store').send({
      currentRevision: source.revision, rendered: renderTemplateSample(source.type, source.body),
    });
  }));

  // Step 3: the body filled with three synthetic nodes, with the core's answer.
  app.post('/api/subscription-templates/dry-run', auth, guarded(async (req, reply) => {
    const input = DryRunSchema.parse(req.body);
    const result = await dryRun(input.type, input.body);
    try {
      await recordTemplateCheck(input.type, input.body, result.check.ok);
    } catch {
      // Checking a draft still works if persisting the optional badge fails.
      req.log.warn('Could not persist subscription template check');
    }
    return reply.send(result);
  }));

  // Step 8: a template file, checked and handed back as a draft, not saved:
  // the editor shows it, the operator runs it dry and saves. `name` is empty,
  // the screen takes the file's.
  app.post('/api/subscription-templates/import', auth, guarded(async (req, reply) => {
    const input = ImportSchema.parse(req.body);
    const draft = importTemplate(input.body, input.type);
    return reply.send({ template: { type: draft.type, name: '', body: draft.body, isDefault: false } });
  }));

  app.put('/api/subscription-templates/:id', auth, guarded(async (req, reply) => {
    const { id } = IdParam.parse(req.params);
    const input = UpdateSchema.parse(req.body);
    return reply.send(await service.updateTemplate(id, input, await revisionActor(req)));
  }));

  app.delete('/api/subscription-templates/:id', auth, guarded(async (req, reply) => {
    const { id } = IdParam.parse(req.params);
    await service.deleteTemplate(id);
    return reply.code(204).send();
  }));

  app.post('/api/subscription-templates/:id/restore-default', auth, guarded(async (req, reply) => {
    const { id } = IdParam.parse(req.params);
    const input = RestoreDefaultBody.parse(req.body ?? undefined);
    return reply.send(await service.restoreDefault(id, input?.expectedCurrentRevision, await revisionActor(req)));
  }));
}
