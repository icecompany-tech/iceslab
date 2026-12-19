import { isDeepStrictEqual } from 'node:util';
import { sign } from 'node:crypto';
import { CORE_ARCHES, type BootstrapCoreVersions, type CoreArch, type CoreInstallRecipe } from '@iceslab/shared';
import { z } from 'zod';
import { prisma } from '../../prisma.js';
import type { NodeCoreInstallation, Prisma } from '../../generated/prisma/client.js';
import { getPanelClientCert } from '../keygen/keygen.service.js';
import { NodeRequestError, NodeTransport } from '../nodes/nodes.transport.js';
import { applyCatalogPatch, CoreVersionIntentError } from '../nodes/node-core-versions.js';
import { CatalogError, resolveNodeCatalog } from './catalog.js';
import { githubAssetUrl } from './artifact-url.js';
import { adapterSchema, managedComponent, primarySources } from './managed-adapters.js';
import { installRecipe, recipeEngine } from './install-recipes.js';

const binary = z.enum(['hysteria', ...adapterSchema.options]);
const installEngine = z.enum([...binary.options, ...recipeEngine.options]);
const status = z.enum(['queued', 'running', 'succeeded', 'failed', 'interrupted']);
const reportVersion = z.string().max(64).regex(/^[a-zA-Z0-9][a-zA-Z0-9._+-]*$/);
const errorCode = z.enum(['UNTRUSTED_RELEASE', 'NODE_INSTALL_BUSY', 'INSTALL_ID_CONFLICT',
  'INSTALL_TICKET_EXPIRED', 'INSTALLER_UNAVAILABLE', 'INSTALL_INTERRUPTED', 'INSTALL_FAILED', 'VERSION_NOT_CONFIRMED',
  'UNSUPPORTED_ARCH', 'INVALID_TICKET', 'INVALID_SELECTION', 'SOURCE_UNAVAILABLE', 'CHECKSUM_MISMATCH', 'RECIPE_INVALID']);
const report = z.object({ id: z.uuid(), engine: installEngine, status, version: reportVersion.optional(),
  toolsVersion: reportVersion.optional(), code: z.string().max(100).optional() });
const health = z.object({ arch: z.enum(CORE_ARCHES).optional(), coreInstallations: z.object({ version: z.literal(1) }).optional(),
  cores: z.array(z.object({ name: z.string(), engine: z.string().optional(), version: z.string().optional(), installed: z.boolean().optional() })).optional() });
const releaseIntent = z.object({ engine: binary, release: z.string().min(1).max(108) }).strict();
const recipeIntent = z.object({ engine: recipeEngine, recipe: installRecipe }).strict();
const intentSchema = z.union([releaseIntent, recipeIntent]).refine(i => !('recipe' in i) || i.recipe.engine === i.engine);
type Intent = z.infer<typeof intentSchema>;
const confirm = { requestId: z.uuid(), confirmed: z.literal(true) };
export const installationInput = z.union([releaseIntent.extend(confirm), recipeIntent.extend(confirm)])
  .refine(i => !('recipe' in i) || i.recipe.engine === i.engine);

const nodeFields = { id: true, address: true, status: true } as const;
type Target = { id: string; address: string; status: string };
const active = ['queued', 'running'];
const expired = (row: NodeCoreInstallation) => +row.expiresAt <= Date.now();
const safeCode = (code?: string) => errorCode.safeParse(code).data ?? 'INSTALL_FAILED';
export function publicOperation(row: NodeCoreInstallation) {
  return { id: row.id, ...intentSchema.parse(row.intent), status: row.status, confirmedByAgent: row.accepted,
    version: row.version, toolsVersion: row.toolsVersion, code: row.code, agentReachable: row.reachable,
    createdAt: row.createdAt, updatedAt: row.updatedAt };
}

export async function installTarget(id: string, db: Prisma.TransactionClient = prisma) {
  const node = await db.node.findFirst({ where: { id, deletedAt: null }, select: nodeFields });
  if (!node) throw new CatalogError(404, 'NODE_NOT_FOUND');
  return node;
}

async function ready(node: Target, intent: Intent) {
  if (node.status === 'disabled') throw new CatalogError(409, 'NODE_DISABLED');
  const result = await new NodeTransport(node).coreInstallHealth().catch(() => { throw new CatalogError(503, 'NODE_UNREACHABLE'); });
  const parsed = health.safeParse(result);
  if (!parsed.success || !parsed.data.coreInstallations) throw new CatalogError(409, 'INSTALLER_UNAVAILABLE');
  const { arch, cores } = parsed.data;
  if (!arch) throw new CatalogError(409, 'NODE_ARCH_UNKNOWN');
  if ((intent.engine === 'tproxy-server' && arch !== 'amd64') || (intent.engine === 'naive' && arch === 'armv7'))
    throw new CatalogError(409, 'UNSUPPORTED_ARCH');
  if ('recipe' in intent && intent.recipe.engine === 'amneziawg' && intent.recipe.moduleTag.startsWith('v1.0.')) {
    const current = cores?.find(c => c.engine === 'amneziawg' || c.name === 'amneziawg');
    if (!current || (current.installed !== false && !/^v?1\.0\./.test(current.version ?? '')))
      throw new CatalogError(409, 'AWG_DOWNGRADE_UNSAFE');
  }
  return arch;
}

async function coreFor(intent: z.infer<typeof releaseIntent>, arch: CoreArch, db: Prisma.TransactionClient) {
  const engine = intent.engine;
  const component = engine === 'hysteria' ? engine : managedComponent(engine);
  const pin = { [component]: intent.release };
  try { await applyCatalogPatch({}, pin, arch, db); }
  catch (e) { if (e instanceof CoreVersionIntentError) throw new CatalogError(409, 'RELEASE_UNAVAILABLE'); throw e; }
  const release = (await resolveNodeCatalog(pin, [engine], db))[component];
  const file = release?.assets?.[arch];
  if (!release || !file) throw new CatalogError(409, 'RELEASE_UNAVAILABLE');
  const repo = release.repo ?? (engine === 'hysteria' ? 'HyNetworks/hysteria' : primarySources[engine].repository);
  const url = file.url ?? githubAssetUrl(repo, release.tag, file.file);
  return { [component]: { ...release, catalog: true, assets: { [arch]: { ...file, url } } } } satisfies BootstrapCoreVersions;
}
async function persist(row: NodeCoreInstallation, patch: Prisma.NodeCoreInstallationUpdateManyMutationInput) {
  // A poll that started before another response cannot undo a terminal state.
  await prisma.nodeCoreInstallation.updateMany({ where: { id: row.id, status: row.status, accepted: row.accepted }, data: patch });
  return prisma.nodeCoreInstallation.findUniqueOrThrow({ where: { id: row.id } });
}
function expectedVersion(row: NodeCoreInstallation) {
  const ticket = JSON.parse(Buffer.from(row.ticket, 'base64url').toString('utf8')) as {recipe?:CoreInstallRecipe; coreVersions?:BootstrapCoreVersions};
  const r = ticket.recipe;
  if (!r) return Object.values(ticket.coreVersions ?? {})[0]?.version;
  return r.engine === 'naive' ? r.caddy.slice(1) : r.engine === 'amneziawg' ? r.moduleTag.slice(1) : r.commit;
}
async function recordReport(row: NodeCoreInstallation, raw: unknown) {
  const parsed = report.safeParse(raw);
  if (!parsed.success || parsed.data.id !== row.id || parsed.data.engine !== row.engine)
    return persist(row, { reachable: true, code: 'INSTALL_STATUS_UNKNOWN' });
  const data = parsed.data;
  if (row.status === 'running' && data.status === 'queued') return row;
  if (data.status === 'succeeded') {
    const intent = intentSchema.parse(row.intent);
    const version = data.version?.replace(/^v/, '');
    const toolsVersion = data.toolsVersion?.replace(/^v/, '');
    const toolsMatch = !('recipe' in intent) || intent.recipe.engine !== 'amneziawg' || toolsVersion === intent.recipe.toolsTag.slice(1);
    if (!version || expectedVersion(row)?.replace(/^v/, '') !== version || !toolsMatch)
      return persist(row, { status:'failed', accepted:true, reachable:true, code:'VERSION_NOT_CONFIRMED' });
  }
  const code = data.status === 'failed' || data.status === 'interrupted' ? safeCode(data.code) : null;
  return persist(row, { status:data.status, reachable:true, accepted:true, version:data.version ?? null, toolsVersion:data.toolsVersion ?? null, code });
}
async function send(row: NodeCoreInstallation, transport: NodeTransport) {
  const cert = await getPanelClientCert();
  const signature = sign('RSA-SHA256', Buffer.from(row.ticket, 'base64url'), cert.privateKeyPem).toString('base64url');
  return transport.submitCoreInstallation(row.id, { ticket: row.ticket, certificate: cert.certPem, signature });
}

async function reconcile(row: NodeCoreInstallation, node: Target, dispatch: boolean) {
  if (!active.includes(row.status)) return row;
  const transport = new NodeTransport(node);
  try {
    let response: unknown;
    try {
      response = await transport.coreInstallation(row.id);
    } catch (e) {
      if (!(e instanceof NodeRequestError) || e.status !== 404) throw e;
      // Only the helper's journal can establish that an operation is missing.
      if (e.body?.error !== 'INSTALL_NOT_FOUND') return persist(row, {reachable:true, code:'INSTALLER_UNAVAILABLE'});
      if (row.accepted) return persist(row, { status:'interrupted', reachable:true, code:'INSTALL_STATUS_LOST' });
      if (expired(row)) return persist(row, { status:'failed', reachable:true, code:'INSTALL_TICKET_EXPIRED' });
      if (node.status === 'disabled') return persist(row, { status:'failed', reachable:true, code:'NODE_DISABLED' });
      if (!dispatch) return persist(row, { reachable:true, code:null });
      try {
        response = await send(row, transport);
      } catch (refusal) {
        // Only a definite refusal to start is terminal. A rejected status read
        // cannot establish whether a previously dispatched operation finished.
        if (refusal instanceof NodeRequestError && [400,401,403,409,410,422].includes(refusal.status))
          return persist(row, {status:'failed', reachable:true, code:safeCode(refusal.body?.error)});
        throw refusal;
      }
    }
    return await recordReport(row, response);
  } catch (e) {
    // A request may have reached the agent even when the response was lost. Keep
    // the operation active until that agent reports its result or a definite refusal.
    if (e instanceof NodeRequestError)
      return persist(row, {reachable:true, code:e.body?.error === 'INSTALLER_UNAVAILABLE' ? 'INSTALLER_UNAVAILABLE' : 'INSTALL_STATUS_UNKNOWN'});
    return persist(row, { reachable:false, code:'NODE_UNREACHABLE' });
  }
}

export async function startInstallation(nodeId: string, operatorId: string, body: unknown) {
  const input = installationInput.parse(body);
  const id = input.requestId;
  const intent = intentSchema.parse('recipe' in input
    ? { engine: input.engine, recipe: input.recipe }
    : { engine: input.engine, release: input.release });
  const node = await installTarget(nodeId);
  let row = await prisma.nodeCoreInstallation.findUnique({ where: { id } });
  if (!row) {
    const arch = await ready(node, intent);
    row = await prisma.$transaction(async db => {
      await db.$queryRaw`SELECT id FROM nodes WHERE id = ${nodeId}::uuid FOR UPDATE`;
      const target = await installTarget(nodeId, db);
      if (target.status === 'disabled' || target.address !== node.address) throw new CatalogError(409, 'NODE_CHANGED');
      const same = await db.nodeCoreInstallation.findUnique({ where: { id } });
      if (same) return same;
      if (await db.nodeCoreInstallation.findFirst({where:{nodeId,status:{in:active}},select:{id:true}}))
        throw new CatalogError(409, 'NODE_INSTALL_BUSY');
      const issuedAt = new Date(), expiresAt = new Date(+issuedAt + 15 * 60_000);
      const selected = 'recipe' in intent ? {recipe:intent.recipe} : {coreVersions:await coreFor(intent, arch, db)};
      const ticket = Buffer.from(JSON.stringify({ purpose:'iceslab.core-install.v1', id, nodeId, engine:intent.engine, arch, issuedAt, expiresAt, ...selected })).toString('base64url');
      return db.nodeCoreInstallation.create({data:{id,nodeId,operatorId,engine:intent.engine,intent,ticket,expiresAt}});
    }).catch(async (e: unknown) => {
      // Independently locked nodes can still race on the globally unique id.
      if (typeof e !== 'object' || !e || !('code' in e) || e.code !== 'P2002') throw e;
      const existing = await prisma.nodeCoreInstallation.findUnique({where:{id}});
      if (existing) return existing;
      throw new CatalogError(409, 'NODE_INSTALL_BUSY');
    });
  }
  if (row.nodeId !== nodeId || !isDeepStrictEqual(intent, row.intent)) throw new CatalogError(409, 'INSTALL_ID_CONFLICT');
  return publicOperation(await reconcile(row, node, true));
}
export async function currentInstallation(nodeId:string, id:string) {
  const node = await installTarget(nodeId);
  const row = await prisma.nodeCoreInstallation.findFirst({where:{id,nodeId}});
  if (!row) throw new CatalogError(404, 'INSTALL_NOT_FOUND');
  return publicOperation(await reconcile(row,node,false));
}
export async function reconcileInstallations() {
  const pending = await prisma.nodeCoreInstallation.findMany({
    where:{status:{in:active},node:{deletedAt:null}},include:{node:{select:nodeFields}},
    orderBy:[{updatedAt:'asc'},{id:'asc'}],take:32,
  });
  for (let i = 0; i < pending.length; i += 4) {
    await Promise.all(pending.slice(i, i+4).map(row => reconcile(row,row.node,true)));
  }
}
