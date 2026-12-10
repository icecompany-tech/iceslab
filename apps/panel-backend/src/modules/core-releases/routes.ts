import { registerInstallationRoutes } from './installations.routes.js';
import { registerManagedRoutes } from './xray-routes.js';
import type { FastifyInstance, FastifyRequest } from 'fastify';
import { z } from 'zod';
import { requireAuth } from '../auth/auth.hook.js';
import { prisma } from '../../prisma.js';
import { Asset, CatalogError, Digest, ENGINE, Label, Settings, Version, allowed, catalog, ensure, hysteriaAssets, hysteriaReleaseReady, native, published, source } from './catalog.js';
import { scan } from './imports.js';
import { catalogInventory, createCatalogEntry } from './entries.js';

import { saveManagedLink } from './xray-catalog.js';
import { validateAssetUrl } from './artifact-url.js';

const fileInput = Asset.pick({ arch: true, file: true }).extend({ sha256: Digest, url: z.string().max(2048).optional() });
const Draft = z.object({
  id: z.uuid().optional(), revision: z.number().int().positive().optional(), label: Label, version: Version,
  files: fileInput.array().max(3), publish: z.boolean(),
});
const base = '/api/core-releases/hysteria';
async function saveDraft(req: FastifyRequest) {
  const input = Draft.parse(req.body);
  ensure(!native.releases.some(r => r.version === input.label), 'LABEL_EXISTS', 409);
  ensure(new Set(input.files.map(a => a.arch)).size === input.files.length, 'DUPLICATE_ARCH');
  const old = input.id ? await prisma.catalogRelease.findUnique({ where: { id: input.id } }) : null;
  const previous = old ? hysteriaAssets(old) : [];
  const repair = old?.published && previous.some(a => !a.url);
  ensure(!input.id || (old?.engine === ENGINE && old.origin === 'custom' && (!old.published || repair)
    && old.revision === input.revision), 'DRAFT_CHANGED', 409);
  if (repair && old) {
    // The label can already be pinned on nodes. Only fill in where the same bytes can be fetched.
    ensure(old.label === input.label && old.version === input.version && previous.length === input.files.length &&
      previous.every(prior => input.files.some(a => a.arch === prior.arch && a.sha256 === prior.sha256)), 'ARTIFACT_IDENTITY_CHANGED', 409);
  }
  const manifest = input.files.map(item => {
    const previousFile = previous.find(a => a.arch === item.arch && a.sha256 === item.sha256 && a.file === item.file);
    const url = item.url ? validateAssetUrl(item.url) : previousFile?.url;
    if (!url || !url.endsWith('/' + item.file)) throw new CatalogError(400, 'ARTIFACT_URL_INVALID');
    return { arch: item.arch, file: item.file, sha256: item.sha256, url, verified: true };
  });
  const publish = Boolean(input.publish || repair);
  ensure(!publish || (manifest.length && allowed(input.version)), 'RELEASE_NOT_READY');
  const data = { label: input.label, version: input.version, manifest, published: publish,
    issue: !manifest.length ? 'NO_FILES' : !allowed(input.version) ? 'VERSION_BLOCKED' : null };
  if (old) {
    const result = await prisma.catalogRelease.updateMany({
      where: { id: old.id, revision: old.revision, published: old.published }, data: { ...data, revision: { increment: 1 } },
    });
    ensure(result.count === 1, 'DRAFT_CHANGED', 409);
    return { id: old.id };
  }
  return prisma.catalogRelease.create({ data: { ...data, engine: ENGINE, origin: 'custom' }, select: { id: true } });
}

export async function coreReleaseRoutes(app: FastifyInstance) {
  const session = { onRequest: [requireAuth, async (req: FastifyRequest) => {
    if (req.apiToken) throw new CatalogError(403, 'ADMIN_SESSION_REQUIRED');
  }] };
  const auth = { onRequest: [...session.onRequest, async (req: FastifyRequest) => {
    if (req.admin?.role !== 'admin') throw new CatalogError(403, 'ADMIN_SESSION_REQUIRED');
  }] };
  app.setErrorHandler((err: Error & { code?: string; statusCode?: number }, _req, reply) => {
    if (err instanceof CatalogError) return reply.code(err.status).send({ error: err.message });
    if (err instanceof z.ZodError) return reply.code(400).send({ error: 'INVALID_RELEASE', message: err.issues[0]?.path.join('.') });
    if (err.code === 'P2002') return reply.code(409).send({ error: 'LABEL_EXISTS' });
    return reply.send(err);
  });
  const langQuery = z.object({ lang: z.enum(['ru', 'en']).default('ru') });
  app.get('/api/core-releases', auth, async req => catalogInventory(langQuery.parse(req.query).lang));
  app.post('/api/core-releases', auth, async (req, reply) =>
    reply.code(201).send(await createCatalogEntry(req.body, langQuery.parse(req.query).lang)));
  const linkInput = { ...auth, bodyLimit: 16 * 1024 };
  app.post('/api/core-releases/:catalogId/custom', linkInput, async req => {
    const { catalogId } = z.object({ catalogId: z.string() }).parse(req.params);
    return saveManagedLink(catalogId, req.body);
  });
  registerManagedRoutes(app, auth, session);
  registerInstallationRoutes(app, auth);
  app.get(base, auth, catalog);
  app.get(base + '/choices', session, async () => {
    const [settings, rows] = await Promise.all([prisma.coreReleaseSource.findUnique({ where: { engine: ENGINE } }),
      prisma.catalogRelease.findMany({ where: { engine: ENGINE, published: true }, select: { label: true, version: true, origin: true, repository: true, tag: true, manifest: true, issue: true }, orderBy: { createdAt: 'desc' } })]);
    const releases = rows.filter(r => allowed(r.version) && hysteriaReleaseReady(r)).map(({ label, version }) => ({ label, version }));
    const label = settings?.recommended ?? native.pinned;
    const recommended = native.releases.some(r => r.version === label) || releases.some(r => r.label === label) ? label : null;
    return { recommended, releases };
  });
  app.put(base + '/source', auth, async req => {
    const input = Settings.parse(req.body);
    const old = await source();
    const result = await prisma.coreReleaseSource.updateMany({
      where: { engine: ENGINE, OR: [{ leaseUntil: null }, { leaseUntil: { lt: new Date() } }] },
      data: { ...input, ...(old.repository !== input.repository ? { checkedAt: null, lastError: null } : {}) },
    });
    ensure(result.count, 'SCAN_RUNNING', 409);
    return { ok: true };
  });
  app.post(base + '/scan', auth, async () => { await scan(true); return { ok: true }; });
  app.post(base + '/custom', linkInput, saveDraft);
  app.post(base + '/:id/publish', auth, async req => {
    const { id } = z.object({ id: z.uuid() }).parse(req.params);
    const { revision } = z.object({ revision: z.number().int() }).parse(req.body);
    const release = await prisma.catalogRelease.findUnique({ where: { id } });
    ensure(release?.engine === ENGINE && allowed(release.version) && hysteriaReleaseReady(release) && !release.issue, 'RELEASE_NOT_READY');
    const result = await prisma.catalogRelease.updateMany({ where: { id, published: false, revision }, data: { published: true, revision: { increment: 1 } } });
    ensure(result.count === 1, 'DRAFT_CHANGED', 409);
    return { ok: true };
  });
  app.put(base + '/recommendation', auth, async req => {
    const { label } = z.object({ label: Label }).parse(req.body);
    const builtin = native.releases.find(r => r.version === label);
    if (!builtin) {
      const release = await published(label);
      ensure(release && allowed(release.version) && hysteriaReleaseReady(release), 'RELEASE_UNAVAILABLE', 409);
    }
    await source();
    await prisma.coreReleaseSource.update({ where: { engine: ENGINE }, data: { recommended: label } });
    return { ok: true };
  });
  // An already issued legacy URL must prompt the operator to obtain fresh installation data.
  app.get('/api/internal/core-files/:sha/:token', { logLevel: 'silent' }, async (_req, reply) =>
    reply.header('Cache-Control', 'no-store').code(410).send({ error: 'FRESH_INSTALL_DATA_REQUIRED' }));
}
