import type { FastifyInstance, onRequestHookHandler } from 'fastify';
import { z } from 'zod';
import { prisma } from '../../prisma.js';
import { CatalogError } from './catalog-error.js';
import { installRecipe, recipeEngine, recipeDetail, recipeSelection, patchRecipes, recipePatchInput } from './install-recipes.js';
import { installTarget, currentInstallation, startInstallation, publicOperation } from './installations.js';

const id = z.object({nodeId:z.uuid()});
const selection = id.extend({engine:recipeEngine});
const update = z.object({recipe:installRecipe.nullable(),expectedRevision:z.number().int().nonnegative()}).strict();

export function registerInstallationRoutes(app: FastifyInstance, auth: {onRequest:onRequestHookHandler[]}) {
  const opts = { ...auth, bodyLimit: 12 * 1024 };
  app.get('/api/core-releases/:engine/recipe', opts, req => {
    return recipeDetail(z.object({engine:recipeEngine}).parse(req.params).engine);
  });
  const nodeRoot = '/api/nodes/:nodeId';
  const selector = nodeRoot + '/core-recipe-selections/:engine';
  app.get(selector, opts, async req => {
    const {nodeId,engine} = selection.parse(req.params);
    const node = await prisma.node.findFirst({where:{id:nodeId,deletedAt:null},select:{coreRecipes:true}});
    if (!node) throw new CatalogError(404,'NODE_NOT_FOUND');
    return recipeSelection(node.coreRecipes,engine);
  });
  app.put(selector, opts, async req => {
    const {nodeId,engine} = selection.parse(req.params);
    const {recipe,expectedRevision} = update.parse(req.body);
    const patch = recipePatchInput.parse({[engine]:recipe});
    return prisma.$transaction(async db => {
      await db.$queryRaw`SELECT id FROM nodes WHERE id = ${nodeId}::uuid FOR UPDATE`;
      const node = await db.node.findFirst({where:{id:nodeId,deletedAt:null},select:{coreRecipes:true}});
      if (!node) throw new CatalogError(404,'NODE_NOT_FOUND');
      if (recipeSelection(node.coreRecipes,engine).revision !== expectedRevision) throw new CatalogError(409,'RECIPE_CHANGED');
      const next = patchRecipes(node.coreRecipes,patch);
      await db.node.update({where:{id:nodeId},data:{coreRecipes:next}});
      return recipeSelection(next,engine);
    });
  });
  const jobs = nodeRoot + '/core-installations';
  app.post(jobs, opts, async (req, reply) => {
    const result = await startInstallation(id.parse(req.params).nodeId,req.admin!.id,req.body);
    return reply.code(202).send(result);
  });
  app.get(jobs, opts, async req => {
    const {nodeId} = id.parse(req.params);
    await installTarget(nodeId);
    const rows = await prisma.nodeCoreInstallation.findMany({where:{nodeId},orderBy:[{createdAt:'desc'},{id:'desc'}],take:50});
    const pending = await prisma.nodeCoreInstallation.findFirst({where:{nodeId,status:{in:['queued','running']}}});
    if (pending && !rows.some(r=>r.id===pending.id)) rows.push(pending);
    return {operations:rows.map(publicOperation)};
  });
  app.get(jobs + '/:id', opts, req => {
    const args = id.extend({id:z.uuid()}).parse(req.params);
    return currentInstallation(args.nodeId,args.id);
  });
}
