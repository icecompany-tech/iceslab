import { registerXrayRoutes } from './xray-routes.js';
import multipart from '@fastify/multipart';
import type { FastifyInstance, FastifyRequest } from 'fastify';
import { z } from 'zod';
import { CORE_ARCHES } from '@iceslab/shared';
import { requireAuth } from '../auth/auth.hook.js';
import { prisma } from '../../prisma.js';
import { Asset, CatalogError, Digest, ENGINE, Label, MAX_FILE, Settings, Version, allowed, artifactOrigin, catalog, ensure, keepBytes, mayDownload, native, published, source, verifyBytes, type AssetMeta } from './catalog.js';
import { fetchBytes, scan } from './imports.js';
import { catalogInventory, createCatalogEntry, uploadXrayFile } from './entries.js';

const fileInput = Asset.pick({ arch: true, file: true }).extend({ sha256: Digest, url: z.string().max(2048).optional() });
const Draft = z.object({
  id: z.uuid().optional(), revision: z.number().int().positive().optional(), label: Label, version: Version,
  files: fileInput.array().max(3), publish: z.boolean(),
});
const base = '/api/core-releases/hysteria';
async function saveDraft(req: FastifyRequest) {
  if (!req.isMultipart()) throw new CatalogError(415, 'EXPECTED_MULTIPART');
  let metadata: unknown;
  const uploads = new Map<string, Uint8Array>();
  for await (const part of req.parts()) {
    if (part.type === 'file') {
      ensure(CORE_ARCHES.some(a => a === part.fieldname) && !uploads.has(part.fieldname), 'INVALID_ARCH');
      uploads.set(part.fieldname, await part.toBuffer());
    } else if (part.fieldname === 'metadata' && typeof part.value === 'string') {
      try { metadata = JSON.parse(part.value); } catch { throw new CatalogError(400, 'INVALID_METADATA'); }
    }
  }
  const input = Draft.parse(metadata);
  ensure(!native.releases.some(r => r.version === input.label), 'LABEL_EXISTS', 409);
  if (input.publish) artifactOrigin();
  ensure(!input.publish || (input.files.length && allowed(input.version)), 'RELEASE_NOT_READY');
  ensure(new Set(input.files.map(a => a.arch)).size === input.files.length, 'DUPLICATE_ARCH');
  ensure([...uploads.keys()].every(key => input.files.some(a => a.arch === key)), 'INVALID_ARCH');
  const old = input.id ? await prisma.catalogRelease.findUnique({ where: { id: input.id } }) : null;
  ensure(!input.id || (old?.origin === 'custom' && !old.published && old.revision === input.revision), 'DRAFT_CHANGED', 409);
  const previous = old ? Asset.array().parse(old.manifest) : [];
  const manifest: AssetMeta[] = [];
  const blobs = new Map<string, Uint8Array>();
  for (const item of input.files) {
    ensure(!(item.url && uploads.has(item.arch)), 'DUPLICATE_FILE');
    const bytes = item.url ? await fetchBytes(item.url) : uploads.get(item.arch);
    if (bytes) {
      verifyBytes(bytes, item.sha256, item.arch);
      blobs.set(item.sha256, bytes);
    } else {
      ensure(previous.some(a => a.arch === item.arch && a.file === item.file && a.verified && a.sha256 === item.sha256), 'FILE_REQUIRED');
    }
    manifest.push({ arch: item.arch, file: item.file, sha256: item.sha256, verified: true });
  }
  return prisma.$transaction(async tx => {
    for (const [sha, bytes] of blobs) await keepBytes(tx, sha, bytes);
    const data = { label: input.label, version: input.version, manifest, published: input.publish, issue: !manifest.length ? 'NO_FILES' : !allowed(input.version) ? 'VERSION_BLOCKED' : null };
    if (old) {
      const result = await tx.catalogRelease.updateMany({ where: { id: old.id, revision: old.revision, published: false }, data: { ...data, revision: { increment: 1 } } });
      ensure(result.count === 1, 'DRAFT_CHANGED', 409);
      return { id: old.id };
    }
    return tx.catalogRelease.create({ data: { ...data, engine: ENGINE, origin: 'custom' }, select: { id: true } });
  }, { timeout: 60000 });
}

export async function coreReleaseRoutes(app: FastifyInstance) {
  await app.register(multipart, { limits: { files: 3, fileSize: MAX_FILE, fields: 1, parts: 4, fieldSize: 16000 } });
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
  app.post('/api/core-releases/:catalogId/custom', auth, async req => {
    const { catalogId } = z.object({ catalogId: z.string() }).parse(req.params);
    return uploadXrayFile(catalogId, req);
  });
  registerXrayRoutes(app, auth, session);
  app.get(base, auth, catalog);
  app.get(base + '/choices', session, async () => {
    const [settings, rows] = await Promise.all([prisma.coreReleaseSource.findUnique({ where: { engine: ENGINE } }),
      prisma.catalogRelease.findMany({ where: { engine: ENGINE, published: true }, select: { label: true, version: true }, orderBy: { createdAt: 'desc' } })]);
    return { recommended: settings?.recommended ?? native.pinned, releases: rows.filter(r => allowed(r.version)) };
  });
  app.put(base + '/source', auth, async req => {
    const input = Settings.parse(req.body);
    if (input.autoPublish) artifactOrigin();
    const old = await source();
    const result = await prisma.coreReleaseSource.updateMany({
      where: { engine: ENGINE, OR: [{ leaseUntil: null }, { leaseUntil: { lt: new Date() } }] },
      data: { ...input, ...(old.repository !== input.repository ? { checkedAt: null, lastError: null } : {}) },
    });
    ensure(result.count, 'SCAN_RUNNING', 409);
    return { ok: true };
  });
  app.post(base + '/scan', auth, async () => { await scan(true); return { ok: true }; });
  app.post(base + '/custom', auth, saveDraft);
  app.post(base + '/:id/publish', auth, async req => {
    const { id } = z.object({ id: z.uuid() }).parse(req.params);
    const { revision } = z.object({ revision: z.number().int() }).parse(req.body);
    artifactOrigin();
    const release = await prisma.catalogRelease.findUnique({ where: { id } });
    const files = Asset.array().parse(release?.manifest ?? []);
    ensure(release && allowed(release.version) && files.length && files.every(a => a.verified && a.sha256) && !release.issue, 'RELEASE_NOT_READY');
    const result = await prisma.catalogRelease.updateMany({ where: { id, published: false, revision }, data: { published: true, revision: { increment: 1 } } });
    ensure(result.count === 1, 'DRAFT_CHANGED', 409);
    return { ok: true };
  });
  app.put(base + '/recommendation', auth, async req => {
    const { label } = z.object({ label: Label }).parse(req.body);
    const version = native.releases.find(r => r.version === label)?.version ?? (await published(label))?.version;
    if (!native.releases.some(r => r.version === label)) artifactOrigin();
    ensure(version && allowed(version), 'RELEASE_UNAVAILABLE', 409);
    await source();
    await prisma.coreReleaseSource.update({ where: { engine: ENGINE }, data: { recommended: label } });
    return { ok: true };
  });
  app.get('/api/internal/core-files/:sha/:token', { logLevel: 'silent' }, async (req, reply) => {
    const { sha, token } = z.object({ sha: Digest, token: Digest }).parse(req.params);
    if (!mayDownload(sha, token)) return reply.code(404).send();
    const file = await prisma.coreReleaseBlob.findUnique({ where: { sha256: sha } });
    if (!file) return reply.code(404).send();
    return reply.header('X-Content-Type-Options', 'nosniff').header('Cache-Control', 'private, no-store')
      .type('application/octet-stream').send(Buffer.from(file.bytes));
  });
}
