import { z } from 'zod';
import { prisma } from '../../prisma.js';
import { NodeRequestError, NodeTransport } from '../nodes/nodes.transport.js';
import { nodeLingering, usersOf } from '../stats/lingering.js';

export const restartInput = z.strictObject({
  engine: z.literal('xray'), scope: z.literal('all-xray-connections'),
  ticket: z.string().regex(/^[a-f0-9]{48}$/), email: z.string().min(1).max(128),
  address: z.union([z.ipv4(), z.ipv6()]),
});
const liveSnapshot = z.object({
  ticket: restartInput.shape.ticket.optional(), complete: z.boolean(),
  sources:z.array(z.enum(['xray','hysteria'])).optional(),
  streams:z.array(z.object({userId:z.string().min(1).max(128),startedAt:z.iso.datetime(),lastActiveAt:z.iso.datetime(),
    bytes:z.string().regex(/^\d{1,20}$/),removed:z.boolean()})).max(100_000).default([]),
  rows: z.array(z.object({email: restartInput.shape.email, address: restartInput.shape.address,
    lastSeen: z.number().int().nonnegative().max(253402300799), removed: z.boolean()})).max(100_000),
});

interface Row {
  userId: string | null; username: string | null; email: string | null; address: string | null;
  lastSeen: string | null; removed: boolean; nodeId: string; nodeName: string; ticket: string | null;
  observedAt: string; engine?: string; bytes?: string; startedAt?: string;
}

export async function listSessions() {
  const nodes = await prisma.node.findMany({where: {deletedAt: null}, select: {id:true,name:true,address:true,status:true},orderBy:{name:'asc'}});
  const rows: Row[] = [];
  const coverage: {nodeId:string; nodeName:string; state:'live'|'partial'|'legacy'|'unavailable';sources?:string[]}[] = [];
  // Bound mTLS fan-out. On old agents only the time-limited lingering observation is available.
  for (let i=0;i<nodes.length;i+=8) {
    await Promise.all(nodes.slice(i,i+8).map(async node=>{
      const id = {nodeId:node.id,nodeName:node.name};
      if (node.status==='disabled') {coverage.push({...id,state:'unavailable'});return;}
      let snap: z.infer<typeof liveSnapshot>;
      try {
        snap=liveSnapshot.parse(await new NodeTransport(node).getLiveSessions());
      } catch(error) {
        const old=error instanceof NodeRequestError && error.status===404;
        const cached=old ? await nodeLingering(node.id) : null;
        for(const u of cached?.users??[]) rows.push({...id,userId:u.userId,username:u.username,email:null,address:null,
          lastSeen:null,removed:true,ticket:null,observedAt:cached!.observedAt});
        coverage.push({...id,state:old?'legacy':'unavailable'});
        return;
      }
      const users=await usersOf([...new Set([...snap.rows.map(r=>r.email),...snap.streams.map(r=>r.userId)])]);
      const observedAt=new Date().toISOString();
      for(const r of snap.rows) {
        const user=users.get(r.email);
        rows.push({...id,userId:user?.id??null,username:user?.username??null,email:r.email,address:r.address,
          lastSeen:new Date(r.lastSeen*1000).toISOString(),removed:r.removed,ticket:snap.ticket??null,engine:'xray',observedAt});
      }
      for(const r of snap.streams) {
        const user=users.get(r.userId);
        rows.push({...id,userId:user?.id??null,username:user?.username??null,email:null,address:null,
          lastSeen:r.lastActiveAt,startedAt:r.startedAt,bytes:r.bytes,removed:r.removed,ticket:null,engine:'hysteria',observedAt});
      }
      coverage.push({...id,state:snap.complete?'live':'partial',sources:snap.sources??['xray']});
    }));
  }
  rows.sort((a,b)=>a.nodeName.localeCompare(b.nodeName)||(a.username??'').localeCompare(b.username??'')||(a.address??'').localeCompare(b.address??''));
  return {rows,coverage};
}
