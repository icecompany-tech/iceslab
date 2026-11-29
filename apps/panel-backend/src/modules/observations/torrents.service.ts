import { z } from 'zod';
import { prisma } from '../../prisma.js';
import { Prisma } from '../../generated/prisma/client.js';
import { redis } from '../../lib/infra/redis.js';
import { eventBus } from '../../lib/infra/event-bus.js';
import { getLogger } from '../../lib/infra/logger.js';
import { NodeRequestError, NodeTransport } from '../nodes/nodes.transport.js';
import { reachOfUsers } from '../users/user-reach.js';

export const settingsKey = 'torrentRecordingPolicy';
export const policySchema = z.strictObject({
  recording: z.boolean(), retentionDays: z.number().int().min(1).max(365),
  threshold: z.number().int().min(1).max(100000), windowHours: z.union([z.literal(1), z.literal(24)]),
  action: z.enum(['record', 'notify', 'disable']),
});
export type TorrentPolicy = z.infer<typeof policySchema>;
export const defaultPolicy: TorrentPolicy = {recording:false,retentionDays:30,threshold:100,windowHours:1,action:'record'};
export async function getPolicy() {
  const row = await prisma.appSetting.findUnique({where:{key:settingsKey}});
  return {settings: row ? policySchema.parse(row.value) : defaultPolicy, version: row?.updatedAt ?? null};
}
export const observationSchema = z.object({
  reporting:z.boolean(),complete:z.boolean().optional(),
  samples:z.array(z.object({id:z.string().regex(/^[0-9a-f]{32}$/),userId:z.uuid(),
    at:z.number().int(),count:z.number().int().min(1).max(2147483647)})).max(8192),
});
const coverageKey = (nodeId:string) => 'torrent:coverage:' + nodeId;

export async function saveObservations(nodeId:string,data:z.infer<typeof observationSchema>,policy:Awaited<ReturnType<typeof getPolicy>>) {
  const version = policy.version;
  if (!policy.settings.recording || !data.reporting || !version) return;
  const now = Date.now();
  const valid = data.samples.filter(s => s.at*1000 >= version.getTime() && s.at*1000 <= now && s.at*1000 >= now-180000);
  if (!valid.length) return;
  const reach = await reachOfUsers([...new Set(valid.map(s => s.userId))],{nodeId});
  const samples = valid.filter(s => reach.get(s.userId)?.has(nodeId));
  if (!samples.length) return;
  const disabled = await prisma.$transaction(async tx => {
    const [activePolicy] = await tx.$queryRaw<{updatedAt:Date}[]>`SELECT updated_at AS "updatedAt" FROM app_settings WHERE key=${settingsKey} FOR SHARE`;
    if (activePolicy?.updatedAt.getTime() !== version.getTime()) return [];
    const additions = new Map<string,string>();
    const disabledUsers: string[] = [];
    const userIds = [...new Set(samples.map(s=>s.userId))].sort();
    // Serialize decisions for a user across nodes and overlapping polls.
    await tx.$queryRaw`SELECT id FROM users WHERE id=ANY(ARRAY[${Prisma.join(userIds)}]::uuid[]) ORDER BY id FOR UPDATE`;
    // A retry may increase a counter. It cannot count the same observation twice.
    for (let i=0;i<samples.length;i+=500) {
      const values=samples.slice(i,i+500).map(s => Prisma.sql`(${nodeId}::uuid,${s.id},${s.userId}::uuid,${new Date(s.at*1000)}::timestamptz,${s.count}::int)`);
      const changed = await tx.$queryRaw<{userId:string;sampleId:string}[]>`INSERT INTO torrent_samples(node_id,sample_id,user_id,at,attempts)
        SELECT v.* FROM (VALUES ${Prisma.join(values)}) AS v(node_id,sample_id,user_id,at,attempts)
        JOIN users u ON u.id=v.user_id AND u.deleted_at IS NULL
        ON CONFLICT(node_id,sample_id) DO UPDATE SET attempts=excluded.attempts
        WHERE torrent_samples.user_id=excluded.user_id AND torrent_samples.at=excluded.at AND torrent_samples.attempts<excluded.attempts
        RETURNING user_id AS "userId",sample_id AS "sampleId"`;
      for(const row of changed) additions.set(row.userId,row.sampleId);
    }
    if(policy.settings.action!=='record') {
      const since=new Date(Math.max(version.getTime(),now-policy.settings.windowHours*3600000));
      for(const [userId,sampleId] of additions) {
        const [window]=await tx.$queryRaw<{count:bigint;acted:boolean}[]>`SELECT sum(attempts)::bigint AS count,
          bool_or(action!='record') AS acted FROM torrent_samples WHERE user_id=${userId}::uuid AND at>=${since}`;
        if(!window || window.acted || window.count<BigInt(policy.settings.threshold))continue;
        if(policy.settings.action==='disable') {
          const changed=await tx.user.updateMany({where:{id:userId,deletedAt:null,status:'active'},data:{status:'disabled'}});
          if(changed.count!==1)continue;
          disabledUsers.push(userId);
        }
        // The local notice or disable reason is recorded in the same transaction.
        await tx.$executeRaw`UPDATE torrent_samples SET action=${policy.settings.action},
          policy_threshold=${policy.settings.threshold},policy_window_hours=${policy.settings.windowHours},observed_count=${window.count} WHERE node_id=${nodeId}::uuid AND sample_id=${sampleId}`;
      }
    }
    return disabledUsers;
  });
  for(const userId of disabled) {
    eventBus.emit('user.updated',{userId,changes:['status']});
    eventBus.emit('user.status-changed',{userId,from:'active',to:'disabled'});
  }
}

export async function pollTorrentObservations() {
  const policy = await getPolicy();
  await prisma.$executeRaw`DELETE FROM torrent_samples WHERE at < ${new Date(Date.now()-policy.settings.retentionDays*86400000)}`;
  if (!policy.version) return;
  const nodes=await prisma.node.findMany({where:{deletedAt:null,status:{notIn:['disabled','unreachable']}},select:{id:true,address:true}});
  for (let i=0;i<nodes.length;i+=8) {
    await Promise.all(nodes.slice(i,i+8).map(async node => {
      try {
        const data=observationSchema.parse(await new NodeTransport(node).torrentObservations(policy.settings.recording));
        await saveObservations(node.id,data,policy);
        if(policy.settings.recording && data.reporting)await redis.set(coverageKey(node.id),data.complete===false?'partial':'1','EX',90);
        else await redis.del(coverageKey(node.id));
      } catch(error) {
        await redis.del(coverageKey(node.id));
        if (!(error instanceof NodeRequestError && [404,409].includes(error.status)))
          getLogger().warn({node:node.id},'Torrent observation unavailable');
      }
    }));
  }
}
export async function torrentCoverage(recording:boolean) {
  const nodes=await prisma.node.findMany({where:{deletedAt:null},select:{id:true}});
  const fresh=recording && nodes.length ? await redis.mget(...nodes.map(n=>coverageKey(n.id))) : [];
  return {totalNodes:nodes.length,reportingNodes:fresh.filter(v=>v==='1').length,partialNodes:fresh.filter(v=>v==='partial').length};
}
