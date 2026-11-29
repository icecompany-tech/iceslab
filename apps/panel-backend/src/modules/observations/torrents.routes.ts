import type { FastifyInstance } from 'fastify';
import { z } from 'zod';
import { audit } from '../audit/audit.hook.js';
import { prisma } from '../../prisma.js';
import { defaultPolicy, getPolicy, policySchema, settingsKey, torrentCoverage } from './torrents.service.js';

const query = z.object({period:z.enum(['24h','7d','30d']).default('7d'),search:z.string().trim().max(128).default(''),
  disabled:z.enum(['true','false']).default('false'),limit:z.coerce.number().int().min(1).max(200).default(50),
  offset:z.coerce.number().int().min(0).max(1000000).default(0)});
const capabilities = {supportedActions:['record','notify','disable']};

export async function torrentRoutes(app:FastifyInstance) {
  app.get('/api/torrents/settings',async()=>({... (await getPolicy()).settings,...capabilities}));
  app.put('/api/torrents/settings',async(req,reply)=>{
    const {confirmAutoDisable, ...value} = policySchema.extend({confirmAutoDisable:z.boolean().optional()}).parse(req.body);
    const result=await prisma.$transaction(async tx=>{
      await tx.$executeRaw`INSERT INTO app_settings(key,value,is_public,updated_at)
        VALUES (${settingsKey},${JSON.stringify(defaultPolicy)}::jsonb,false,now()) ON CONFLICT (key) DO NOTHING`;
      const [row]=await tx.$queryRaw<{value:unknown}[]>`SELECT value FROM app_settings WHERE key=${settingsKey} FOR UPDATE`;
      const earlier=policySchema.parse(row?.value);
      if(value.recording && value.action==='disable' && (!earlier.recording || earlier.action!=='disable' ||
          value.threshold!==earlier.threshold || value.windowHours!==earlier.windowHours) && confirmAutoDisable!==true) return null;
      const changed=(Object.keys(defaultPolicy) as (keyof typeof value)[]).filter(k=>earlier[k]!==value[k]);
      if(changed.length)await tx.appSetting.update({where:{key:settingsKey},data:{value}});
      return changed;
    });
    if (!result) return reply.code(409).send({error:'TORRENT_CONFIRM_REQUIRED'});
    if (result.length) audit(req,{action:'settings.update',target:{kind:'settings',id:null,label:'BitTorrent'},detail:{changed:result}});
    return {...value,...capabilities};
  });
  app.get('/api/torrents/attempts',async req=>{
    const q=query.parse(req.query);
    const policy=await getPolicy();
    const days=Math.min(policy.settings.retentionDays,{'24h':1,'7d':7,'30d':30}[q.period]);
    const now=new Date();
    const since=new Date(now.getTime()-days*86400000);
    const thresholdSince=new Date(Math.max(policy.version?.getTime() ?? 0, now.getTime()-policy.settings.windowHours*3600000));
    const [result]=await prisma.$queryRaw<{rows:Record<string,unknown>[];total:number;counts:{all:number;disabled:number}}[]>`
      WITH grouped AS (
        SELECT u.id AS "userId", u.username,n.id AS "nodeId",n.name AS "nodeName",'xray' AS engine,
          max(s.at) AS "lastAttemptAt",sum(s.attempts)::bigint AS count, u.status='disabled' AS disabled,
          coalesce((array_agg(s.action ORDER BY s.at DESC,s.sample_id DESC) FILTER (WHERE s.action!='record'))[1],'record') AS action,
          (array_agg(jsonb_build_object('at',s.at,'threshold',s.policy_threshold,'windowHours',s.policy_window_hours,'attempts',s.observed_count) ORDER BY s.at DESC,s.sample_id DESC)
            FILTER (WHERE s.action!='record' AND s.policy_threshold IS NOT NULL))[1] AS "actionDetails",
          (SELECT coalesce(sum(all_events.attempts),0)>=${policy.settings.threshold} FROM torrent_samples all_events WHERE all_events.user_id=u.id AND all_events.at>=${thresholdSince}) AS "thresholdReached"
        FROM torrent_samples s JOIN users u ON u.id=s.user_id AND u.deleted_at IS NULL
        JOIN nodes n ON n.id=s.node_id AND n.deleted_at IS NULL
        WHERE s.at>=${since} AND (strpos(lower(u.username),lower(${q.search}))>0 OR strpos(lower(n.name),lower(${q.search}))>0)
        GROUP BY u.id,n.id
      ), visible AS (SELECT * FROM grouped WHERE NOT ${q.disabled==='true'} OR disabled),
      page AS (SELECT * FROM visible ORDER BY "lastAttemptAt" DESC,"userId","nodeId" OFFSET ${q.offset} LIMIT ${q.limit})
      SELECT coalesce((SELECT jsonb_agg(to_jsonb(page) ORDER BY "lastAttemptAt" DESC,"userId","nodeId") FROM page),'[]'::jsonb) AS rows,
      (SELECT count(*)::int FROM visible) AS total,
      (SELECT jsonb_build_object('all',count(*),'disabled',count(*) FILTER (WHERE disabled)) FROM grouped) AS counts`;
    return {...result,coverage:await torrentCoverage(policy.settings.recording)};
  });
}
