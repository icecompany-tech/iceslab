import type { FastifyInstance } from 'fastify';
import { z } from 'zod';
import { requireAuth } from '../auth/auth.hook.js';
import { audit } from '../audit/audit.hook.js';
import { NodeRequestError, NodeTransport } from '../nodes/nodes.transport.js';
import { prisma } from '../../prisma.js';
import { listSessions, restartInput } from './sessions.js';
import { torrentRoutes } from './torrents.routes.js';

export async function observationRoutes(app:FastifyInstance) {
  app.addHook('onRequest',requireAuth);
  app.addHook('onRequest',async (req,reply)=>{
    reply.header('Cache-Control','no-store');
    if(req.apiToken) return reply.code(403).send({error:'OPERATOR_SESSION_REQUIRED'});
  });
  app.get('/api/sessions', async ()=>listSessions());
  app.post('/api/nodes/:id/sessions/restart',async (req,reply)=>{
    const {id}=z.object({id:z.uuid()}).parse(req.params);
    const body=restartInput.parse(req.body);
    const node=await prisma.node.findFirst({where:{id,deletedAt:null},select:{id:true,address:true,name:true,status:true}});
    if(!node)return reply.code(404).send({error:'NODE_NOT_FOUND'});
    audit(req,{action:'node.sessions.restart',target:{kind:'node',id,label:node.name}});
    if(node.status==='disabled')return reply.code(409).send({error:'NODE_DISABLED'});
    try {
      const result=await new NodeTransport(node).restartSessionCore(body);
      if(result?.restarted!==true)return reply.code(502).send({error:'RESTART_UNCONFIRMED'});
      return {restarted:true};
    } catch(error) {
      if(error instanceof NodeRequestError && error.status===409)return reply.code(409).send({error:'STALE_SESSION'});
      if(error instanceof NodeRequestError && error.status===404)return reply.code(409).send({error:'UPDATE_AGENT'});
      return reply.code(502).send({error:'RESTART_UNCONFIRMED'});
    }
  });
  await torrentRoutes(app);
}
